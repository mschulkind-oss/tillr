---
title: "The Item Judge and Lifecycle in Tillr — implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-03
planning-actions: none
depends-on:
  - tillr-judge-and-lifecycle.md
summary: "Companion implementation plan for tillr-judge-and-lifecycle.md against HEAD de8990ce49e3: every task is built, including seat-obstacle-policy (OQ-JL5 Option A, 3ec96100)."
---

# The Item Judge and Lifecycle in Tillr — implementation plan

**Status:** 2026-12-03 (verified at `de8990ce49e3`; `MEASURED: go test -C tools/tillr-drain -timeout 60s ./internal/policy ./internal/triage -run 'TestPolicyCheckRejectsNonEmptyEscalate|TestRouteObstacleSeatLeavesRoutingToDesignSeat' and go test -C tools/tillr-drain -timeout 60s ./drain -run '^(TestASeatObstacleRoutesDirectlyToDesignSeat|TestPolicyRejectsNonEmptyEscalate|TestTheShippedPoliciesPassCheckWithoutEscalation)$' pass`). Every task in this plan has landed on `HEAD`.
**Design:** [`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md)
**Design stamped at:** `2967d597c004ed4bc18724076d381c1d3a46a6d5`
**Tree stamped at:** `de8990ce49e3d8101138019b3ccbe062bc6c3640`

## Ground truth on the tree

Surveyed against `de8990ce49e3d8101138019b3ccbe062bc6c3640`:

- **Already built on `HEAD`:**
  - `D-JL15` and `D-JL40` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#48-planning-time-fork-delivery-the-delivery-obstacle-and-patch-branch-refusal-d-jl15)): commits `0b93367d` and `9725b59f` add `ObstacleDelivery` (`FORK`) parsing across `tillr-run` and `tillr-drain`, brief templates, and shared obstacle test vectors, and route valid `delivery` obstacles in both `routeObstacle` and `settleNodeFormat` to restage items onto the named fork.
  - `D-JL32` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32)): commit `5522d9d5` injects the landed design answer into the returned worker's brief (`retry_brief.go`) and holds repeated same-kind obstacles on `repeated-obstacle` without requiring identical `EVIDENCE` (`answered_obstacle.go`).
  - `D-JL33` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#420-leftover-work-in-a-lane-is-an-alert-never-an-automatic-sweeper-d-jl33)): commits `9a154b4d` and `e1b7cf26` check `git status --porcelain --untracked-files=all` in `ensureWorktree` (`stage.go`) on any existing worktree before reuse or clearing, refusing uncovered dirty or untracked files even when `HEAD` is contained in `BaseSHA` or `trunkRef`.
  - `D-JL37` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#425-every-staging-refusal-held-for-the-operator-uses-stage-failed-and-accepts-tillr-drain-retry-d-jl37)): commit `6fe99905` unifies per-item staging refusals onto `stage-failed` and accepts the unstarted held `run_id` in `AuthorizeRetry` (`drain.retry.stage`).
  - `D-JL38` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#426-operator-retry-of-a-refused-piece-from-kept-work-and-exit-zero-runs-with-no-report-d-jl38)): commits `3d56b735` and `6662c2e0` add `operatorRetryCandidate` / `keptPieceCandidate` and `joinmerge.ReplayRange` for kept-piece operator retries, settle exit-zero agent runs lacking a report as `RefusalReportMissing` (`agentReportMissing` / `refuseReportMissing`) without falling back to raw logs, complete single-dispatched and non-passing concurrent-writer examinations, and auto-clear pre-fix `"examination released run "` `settle-failed` holds (`releaseUnsettledExaminationFaults`).
  - `D-JL39` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#427-provider-refused-turns-stopping-unreadable-report-restarts-and-parallel-reader-fault-races-d-jl39)): commits `ab4bfb37` and `3d56b735` classify final Pi `stopReason == "error"` turns as `EndProviderError` / `AttemptInfrastructure`, stop unreadable-report workflow restarts after one restart via `UnreadReportRestart` and `RefusalReportMissing` (`"report-missing"`), and synchronize `activeBrackets`, `claimParallelReplacement`, and stage/launch coordinators with examination and `ReadItemFaults`.
  - `D-JL41` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#428-read-only-step-worktree-boundary-refusals-d-jl41)): commit `6ceb7f3b` returns a read-only agent step's first worktree boundary refusal to the same step cleanly at `nodeBase` (`readOnlyBoundaryReturn`, `readOnlyBoundaryReturnTo`, `ReadOnlyEscape`) while pinning unauthorized commits at `refs/tillr/runs/<run>` and preserving dirty edits at `refs/tillr/preserved/<run>` without advancing `refs/tillr/items/<item>`, holds on `boundary-scope-escape` on repeat, and pins the route with `TestReadOnlyBoundaryReturnAndRepeatHold` and updated `TestWorkflowReadOnlyEscapeStopsNextNode`.
  - `D-JL26` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)): single-profile quota refusal waits as `backend-window`, while multi-profile `--profiles` switching landed in `37dc7d0a` and `52496df7` under [`tillr-quota-profile-switching.md`](../reference/tillr-quota-profile-switching.md#why-its-this-way).
  - [`OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5) / `seat-obstacle-policy`: commit `3ec96100` removes automatic model escalation on tested `seat` obstacles (`RouteObstacle`, `routeObstacle`, `plan.go`), refuses non-empty `escalate` entries in `Policy.CheckEscalate` while keeping `SeatEscalatedKind` registered for historical events, removes `"escalate"` from `config/tillr/backend-policy.json`, updates the brief templates and `tools/tillr-drain/README.md`, and pins the behavior with unit and loop tests.
- **Ready to build in this plan (`Waits on questions: none`):**
  - None (all tasks are built).
- **Held on open questions:**
  - None ([`OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5) was settled on 2026-12-02).

## Map and traps

- **Every edit under `tools/tillr*` requires `just format` and `just pack-sync` in the same commit.** `tools/tillr/cmd/pack-sync-check` fails at the gate whenever `yolo-packs/tillr/files/local/share/tillr/` drifts from `tools/tillr*`.
- **`TestArchitecture` in `tools/tillr-drain/drain/` caps non-orchestration domain files in package `drain` and field/mutex counts on `struct Loop`.** Add no new domain `.go` file in `tools/tillr-drain/drain/` (place policy helpers in `tools/tillr-drain/internal/policy/`), keep `*_bridge.go` / `*_aliases.go` wrappers at most 10 lines, and run `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.

## Sequenced or owned elsewhere

- **Failure fingerprinting, fleet trip, pre-admission probes, and diagnosis tickets ([Section 4.24](./tillr-judge-and-lifecycle.md#424-diagnosing-a-repeated-failure-the-unbuilt-mechanism)):** sequenced by [`docs/tillr/roadmap.md`](../tillr/roadmap.md) after landing velocity, because the fingerprint router reads rolling-tier gate results. Tasks for Section 4.24 will be added once landing velocity defines that result schema.
- **Terminal and ended-item lane reclamation (`discardTerminalLane` in `preserve_hold.go` and `reclaimEndedItemLanes` in `ended_item_lane.go`):** governed by [`OQ-EW2`](./tillr-ended-item-saves.md#OQ-EW2) and [`OQ-EW3`](./tillr-ended-item-saves.md#OQ-EW3) in [`tillr-ended-item-saves.md`](./tillr-ended-item-saves.md).
- **Universal landing and obstacle tool calls across adapters:** tracked in [`tillr-landing-call.md`](./tillr-landing-call.md).
- **Worker objections naming another item by ID:** tracked in [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md#33-endings).

## Tasks

### Task seat-obstacle-policy: Remove automatic seat escalation and route tested seat obstacles to design

**Status:** Built (`3ec96100`). [`OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5) settled on Option A (2026-12-02): stop automatic escalation to a stronger model on a worker's `seat` obstacle and route tested `seat` obstacles directly to the `design` seat to plan or split the work. Commit `3ec96100` updated `tools/tillr-drain/internal/triage/obstacle_route.go`, `tools/tillr-drain/drain/obstacle_route.go`, `tools/tillr-drain/internal/policy/seat_escalation.go`, `tools/tillr-drain/internal/policy/policy.go`, `tools/tillr-drain/drain/plan.go`, `config/tillr/backend-policy.json`, the brief templates, and `tools/tillr-drain/README.md`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain ./internal/policy ./internal/triage ./drain -run 'TestSeat|TestObstacle|TestPolicy'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/triage/obstacle_route.go` and `tools/tillr-drain/drain/obstacle_route.go` stop calling `EscalateSeat` on `ObstacleSeat` and route every tested `seat` obstacle directly to the `design` seat (raising a design conflict asking for a plan or split, or an owner hold for generated repair items) without writing `drain.seat-escalated`; `tools/tillr-drain/drain/plan.go` no longer overrides a seat's backend from historical `drain.seat-escalated` events.
  - **c2:** `tools/tillr-drain/internal/policy/policy.go` and `tools/tillr-drain/internal/policy/seat_escalation.go` reject non-empty `escalate` policy entries in `Policy.Validate` (keeping `SeatEscalatedKind` registered so historical store events remain readable), remove `"escalate"` from `config/tillr/backend-policy.json`, and update the `seat` obstacle wording in `tools/tillr-run/backends/brief-template.md`, `tools/tillr-run/backends/brief-template-non-landing.md`, `config/tillr/brief-template.md`, and `tools/tillr-drain/README.md` to state that `seat` routes to the `design` seat rather than a stronger model.
  - **c3:** Targeted tests in `tools/tillr-drain/internal/policy`, `tools/tillr-drain/internal/triage`, and `tools/tillr-drain/drain` verify direct `design`-seat routing on tested `seat` obstacles and `Policy.Validate` refusal of non-empty `escalate`, `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes, and `just format` and `just pack-sync` leave zero drift.
