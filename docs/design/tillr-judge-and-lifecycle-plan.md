---
title: "The Item Judge and Lifecycle in Tillr — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-11-28
planning-actions: none
depends-on:
  - tillr-judge-and-lifecycle.md
summary: "Companion implementation plan for tillr-judge-and-lifecycle.md against HEAD b54074b7: five ready single-commit tasks covering OBSTACLE: delivery (D-JL15, D-JL40), kept-piece operator retry and missing-report / concurrent-writer settlement (D-JL38), and trunk-contained dirty-lane staging refusal (D-JL33), plus one task held on OQ-JL5."
---

# The Item Judge and Lifecycle in Tillr — implementation plan

**Design:** [`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md)
**Design stamped at:** `a79838fb2348c6bf1b416f0308c5c7db1fc382b5`
**Tree stamped at:** `b54074b7fd4e7099aa52f8c9f42a961ae5fcb56b`

## Ground truth on the tree

Surveyed against `b54074b7fd4e7099aa52f8c9f42a961ae5fcb56b`:

- **Already built on `HEAD`:**
  - `D-JL32` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32)): commit `5522d9d5` injects the landed design answer into the returned worker's brief (`retry_brief.go`) and holds repeated same-kind obstacles on `repeated-obstacle` without requiring identical `EVIDENCE` (`answered_obstacle.go`).
  - `D-JL37` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#425-every-staging-refusal-held-for-the-operator-uses-stage-failed-and-accepts-tillr-drain-retry-d-jl37)): commit `6fe99905` unifies per-item staging refusals onto `stage-failed` and accepts the unstarted held `run_id` in `AuthorizeRetry` (`drain.retry.stage`).
  - `D-JL39` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#427-provider-refused-turns-stopping-unreadable-report-restarts-and-parallel-reader-fault-races-d-jl39)): commits `ab4bfb37` and `3d56b735` classify final Pi `stopReason == "error"` turns as `EndProviderError` / `AttemptInfrastructure`, stop unreadable-report workflow restarts after one restart via `UnreadReportRestart` and `RefusalReportMissing` (`"report-missing"`), and synchronize `activeBrackets`, `claimParallelReplacement`, and stage/launch coordinators with examination and `ReadItemFaults`.
  - `D-JL26` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)): single-profile quota refusal waits as `backend-window`, while multi-profile `--profiles` switching landed in `37dc7d0a` and `52496df7` under [`tillr-quota-profile-switching.md`](./tillr-quota-profile-switching.md#decision-ledger).
- **Ready to build in this plan (`Waits on questions: none`):**
  - `D-JL15` and `D-JL40` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#48-planning-time-fork-delivery-the-delivery-obstacle-and-patch-branch-refusal-d-jl15)): `OBSTACLE: delivery` (`FORK`) across `tillr-run` and `tillr-drain` (`delivery-contract` and `delivery-route`).
  - `D-JL38` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#426-operator-retry-of-a-refused-piece-from-kept-work-and-exit-zero-runs-with-no-report-d-jl38)): kept-piece commit replay on operator retries (`retry-kept-pieces`), plus agent-only `Kind == "report"` reading in `LogTail`, immediate `RefusalReportMissing` on first exit-zero runs with no report, concurrent-writer examination completion, and auto-clearing pre-fix `"examination released run "` `settle-failed` holds (`empty-report-and-parallel-settle`).
  - `D-JL33` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#420-leftover-work-in-a-lane-is-an-alert-never-an-automatic-sweeper-d-jl33)): refusing an idle lane that holds uncovered uncommitted or untracked files even when its `HEAD` is contained in `BaseSHA` or `trunkRef` (`refuse-dirty-trunk-lane`).
- **Held on [`OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5):**
  - Whether a tested `seat` obstacle routes to `design` with `escalate` removed, keeps automatic escalation, or holds for operator confirmation (`seat-obstacle-policy`).

## Map and traps

- **Every edit under `tools/tillr*` requires `just format` and `just pack-sync` in the same commit.** `tools/tillr/cmd/pack-sync-check` fails at the gate whenever `yolo-packs/tillr/files/local/share/tillr/` drifts from `tools/tillr*`.
- **`TestArchitecture` in `tools/tillr-drain/drain/` caps non-orchestration domain files in package `drain`.** Put new worktree-free Git replay helpers in `tools/tillr-drain/internal/joinmerge/`, fork-delivery helpers in `tools/tillr-drain/internal/boundary/`, and report-reading / seat-escalation policy helpers in `tools/tillr-drain/internal/policy/`, keeping `tools/tillr-drain/drain/` files thin orchestration callers.
- **Shared obstacle test vectors cross module boundaries.** Both `tools/tillr-run/pi_keep_going_test.go` and `tools/tillr-drain/drain/obstacle_test.go` plus `TestObstacleCallRoutesEqualToFooterAndDeliversReplies` (`tools/tillr-drain/drain/obstacle_route_test.go`) read `tools/tillr-run/backends/pi/testdata/obstacle-cases.json`. Adding `"delivery"` cases there requires `obstacle.go`, `keep-going.ts`, `obstacle.ts`, `claude/landing.go`, and `TestObstacleCallRoutesEqualToFooterAndDeliversReplies` to agree in the same commit (`delivery-contract`).
- **Both `requestWordsFor` and `PlanDelivery` sit in front of repository workers.** In `tools/tillr-drain/drain/obstacle_route.go`, `routeObstacle` currently returns `false` early when `requestWordsFor` is non-nil (sending filed CLI requests to `reportedBlock`). And whenever `bin/pi-forks.list` exists, `PlanDelivery` (`tools/tillr-drain/internal/boundary/delivery.go`) wraps `single-worker@v1` into `classify -> work`, so repository runs settle through `settleNodeFormat` in `tools/tillr-drain/drain/workflow.go` as well as `routeObstacle`. `delivery-route` must intercept `ObstacleDelivery` in both places before `requestWordsFor` and `reportedBlock`, and must clear the lane's repository `SessionIDFile` so the restaged fork worker does not resume a repository-cwd transcript inside `.forks/<name>`.
- **`RefusalReportMissing` already exists from `3d56b735`.** `empty-report-and-parallel-settle` extends the existing `RefusalReportMissing` (`"report-missing"`) path in `tools/tillr-drain/drain/` to first exit-zero agent runs lacking `Kind == "report"` or carrying whitespace-only report text, rather than defining a duplicate constant.

## Sequenced or owned elsewhere

- **Failure fingerprinting, fleet trip, pre-admission probes, and diagnosis tickets ([Section 4.24](./tillr-judge-and-lifecycle.md#424-diagnosing-a-repeated-failure-the-unbuilt-mechanism)):** sequenced by [`docs/tillr/roadmap.md`](../tillr/roadmap.md) entry 18 after landing velocity (entry 17), because the fingerprint router reads rolling-tier gate results. Tasks for Section 4.24 will be added once landing velocity defines that result schema.
- **Terminal and ended-item lane reclamation (`discardTerminalLane` in `preserve_hold.go` and `reclaimEndedItemLanes` in `ended_item_lane.go`):** governed by [`OQ-EW2`](./tillr-ended-item-saves.md#OQ-EW2) and [`OQ-EW3`](./tillr-ended-item-saves.md#OQ-EW3) in [`tillr-ended-item-saves.md`](./tillr-ended-item-saves.md).
- **Universal landing and obstacle tool calls across adapters:** tracked in [`tillr-landing-call.md`](./tillr-landing-call.md).
- **Worker objections naming another item by ID:** tracked in [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md#33-endings).

## Tasks

### Task delivery-contract: Add delivery obstacle parsing across adapters and briefs

When a worker discovers mid-run that its change belongs in an upstream fork checkout rather than the parent repository, the worker needs a structured way to report which fork owns the change instead of guessing or failing. Today the `delivery` obstacle kind is listed in the lifecycle design table, yet neither the worker brief templates, the Pi and Claude ending validators, nor the drain's obstacle parser recognize `OBSTACLE: delivery` with `FORK: <name>`. Adding `delivery` (`FORK`) across every parser and brief template gives footer-based and tool-based runs one shared syntax before the drain routes it.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-run . ./claude -run 'TestPiKeepGoing|TestObstacle' && go test -C tools/tillr-drain ./drain -run 'TestObstacle'`
- **Criteria:**
  - **c1:** `ObstacleDelivery` (`"delivery"`) with required field `"FORK"` is accepted by `tools/tillr-drain/drain/obstacle.go`, `tools/tillr-run/backends/pi/keep-going.ts`, `tools/tillr-run/backends/pi/obstacle.ts`, and `tools/tillr-run/claude/landing.go`, and rejects missing, multi-token, comma-separated, or slash-containing `FORK` values as incomplete obstacles.
  - **c2:** Both worker brief templates (`tools/tillr-run/backends/brief-template.md` and `config/tillr/brief-template.md`) and `OBSTACLE_CONTRACT` document `delivery` (`FORK`) for changes belonging to a fork checkout the run was not staged for.
  - **c3:** `tools/tillr-run/backends/pi/testdata/obstacle-cases.json` covers valid and invalid `delivery` obstacle cases (missing `FORK`, multi-token or path-slashed `FORK`, footer form, and `obstacle` tool-call form), `TestObstacleCallRoutesEqualToFooterAndDeliversReplies` passes, and `just format` plus `just pack-sync` leave zero drift.

### Task delivery-route: Route delivery obstacles to restage items onto forks

Once a worker can report `OBSTACLE: delivery` with `FORK: <name>`, the drain loop must restage that item onto `.forks/<name>` instead of opening a design conflict or resuming a repository session inside the fork checkout. Because repository runs in fork-enabled repositories execute inside `PlanDelivery`'s `classify -> work` wrapper or `planned-build@v1` (and filed CLI requests carry `requestWordsFor`), both single-worker obstacle routing and workflow writing-node settlement must validate `FORK` against `bin/pi-forks.list`, preserve any repository edits already made, record the updated `drain.delivery-decision`, and start a fresh session on the fork checkout.

- **Seat:** `build`
- **After:** `delivery-contract`
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain ./internal/boundary ./drain -run 'TestDelivery|TestObstacle'`
- **Criteria:**
  - **c1:** `routeObstacle` (`tools/tillr-drain/drain/obstacle_route.go`, ahead of the `requestWordsFor` bypass so `tillr item request` items are covered) and `settleNodeFormat` (`tools/tillr-drain/drain/workflow.go`, on writing agent nodes of `classify -> work` and `planned-build@v1` before `reportedBlock`) validate `FORK` against `DeliveryCatalog` (`bin/pi-forks.list`) using helper logic in `tools/tillr-drain/internal/boundary/`.
  - **c2:** When the repository declares no forks, when `FORK` is absent from `DeliveryCatalog`, when the lane is already staged on `.forks/<FORK>`, or when the item is a generated repair item, settlement returns `RefusalNoOp` to the same worker session naming the valid fork names (or why `delivery` does not apply) without restaging or opening a design conflict.
  - **c3:** On a valid `delivery` obstacle from a repository-staged run, settlement appends `drain.delivery-decision` (`{"kind": "fork", "fork": "<name>"}` when clean at `base`, or `{"kind": "both", "fork": "<name>"}` after `abandon` preserves repository commits or dirty files under `refs/tillr/preserved/<run>`), clears any repository `judge_graph` workflow selection so the next pass plans the fork delivery cleanly, and clears the lane's repository session ID so the fork piece starts a fresh session in `.forks/<name>`.
  - **c4:** Regression tests cover both footer and `obstacle`-tool `delivery` reports across single-worker, filed-request, `classify -> work`, and `planned-build@v1` runs (clean fork restage, dirty repository preservation into `"both"`, and unknown-fork `RefusalNoOp`), and `just format` plus `just pack-sync` leave zero drift.

### Task retry-kept-pieces: Add kept-piece commit replay for operator retries

When a multi-piece workflow fails on a later writing piece because that piece touched a path outside its write scope (`RefusalFence`) and the operator authorizes `tillr drain retry`, the planner currently ignores the commits already passed by earlier pieces and stages the retried piece onto bare trunk. Staging a late piece on bare trunk discards all prior work from the attempt, or leaves a concurrent writer's node checkout missing the item frontier. Replaying kept piece commits onto the current trunk without a worktree restores the item's completed pieces when clean and falls back to stage `0` with recorded conflict paths only when earlier pieces genuinely conflict with moved trunk.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain ./internal/joinmerge ./drain -run 'TestReplayRange|TestOperatorRetry|TestKeptPiece'`
- **Criteria:**
  - **c1:** `ReplayRange` in `tools/tillr-drain/internal/joinmerge/` replays a commit range onto a target tip without a worktree (`git merge-tree --write-tree` and `git commit-tree` using the repository's configured Git identity, preserving author dates, and filtering generated `PackMirrorModule` conflicts via `boundary`).
  - **c2:** `operatorRetryCandidate` and `keptPieceCandidate` (`tools/tillr-drain/drain/retry_candidate.go`, wired into `planItems` and `decide` in `plan.go`) restore kept work when `tillr drain retry` supersedes a `RefusalFence`-refused writing stage (`!e.Restart`): keeping `base..nodeBase` and clean `nodeBase..head` (plus passed concurrent sibling `NodePinRef`s) when trunk has not moved or replays cleanly, keeping `replayedBase` with conflict notes in `retryCandidateBrief` when only `nodeBase..head` conflicts, and resetting to stage `0` with `ReplayConflict` (`LaneStager.Stage` skipping `ItemPinRef` restoration onto cold worktrees) when earlier pieces fail to replay.
  - **c3:** `ensureNodeWorktree` (`tools/tillr-drain/drain/stage.go`) cuts concurrent-writer node checkouts from `worktreeSpec.BaseSHA` when `!spec.Continue` and from the primary worktree's `HEAD` when `spec.Continue` holds, `carryReturnedNodeInputs` (`worker_session.go`) carries passed prior and concurrent sibling nodes, `TestArchitecture` passes, and `just format` plus `just pack-sync` leave zero drift.

### Task empty-report-and-parallel-settle: Prevent missing worker reports from bypassing refusal settlement

When an agent run exits `0` without producing a `report` artifact (or produces a whitespace-only report), two bugs hide what happened: `LogTail` falls back to `Kind == "log"` where echoed prompt text can contain `RESULT:`, and serial workflow nodes take an unreadable-report restart instead of returning a `report-missing` refusal to the builder. Meanwhile, single-dispatched or non-passing concurrent writers can return from `settleNodeFormat` or `settleParallelWriters` without calling `advanceNode` or `markExamined`, leaving the item stuck on `settle-failed` (`"examination released run ..."`). Restricting agent report reads to `Kind == "report"`, settling first exit-zero no-report runs as `RefusalReportMissing`, completing concurrent-writer examination, and auto-clearing pre-fix unsettled-examination faults closes all three failure modes.

- **Seat:** `build`
- **After:** `retry-kept-pieces`
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain ./internal/policy ./drain -run 'TestLogTail|TestReportMissing|TestParallelWriter|TestPreFixSettleFailed'`
- **Criteria:**
  - **c1:** `LogTail` (`tools/tillr-drain/internal/policy/failover.go`) reads only `Kind == "report"` when `rec.Backend != "command"` and `rec.ArtifactRefs` is non-empty, while `command` and in-process `join` runs continue reading `Kind == "log"`.
  - **c2:** Any worker or workflow agent node (excluding `evaluator_slot` under `D-JL20` and design runs under `D-JL9`) that exits `0` outside `AttemptInfrastructure` with no accepted ending or landing call and either lacks `Kind == "report"` or has whitespace-only report text settles immediately on the first occurrence as `RefusalReportMissing` (`"report-missing"`), preserving any non-base `ItemPinRef` in `pinLane` when `head == base` while keeping the one-restart rule of `D-JL39` for non-empty reports lacking a recognized `RESULT:` footer.
  - **c3:** `settleNodeFormat` (`workflow.go`) defers successor advancement on `isParallelWriterDecision(d)` only when `len(d.Parallel) > 0`, advancing or calling `markExamined` when `len(d.Parallel) == 0`, and `settleParallelWriters` (`parallel.go`) calls `markExamined` when `!allPassed` and no replacement `nodeAdvancedKind` superseded the group run.
  - **c4:** `observeAndSyncTrunk` (`heavy_loop.go`) automatically clears active `ReasonSettleFailed` holds whose detail starts `"examination released run "` when the named unsettled workflow run now settles under `c2` or `c3`, restoring `operatorRetryCandidate(d.ItemID, d.SupersedesRunID)` when a pre-fix bare retry run settles as `RefusalReportMissing`, and `just format` plus `just pack-sync` leave zero drift.

### Task refuse-dirty-trunk-lane: Prevent staging from wiping uncommitted files on trunk lanes

Under `D-JL33`, unexpected leftover work in an idle lane must raise `drain.lane-refused` (`drain-lane-refused`) rather than disappearing into an automatic cleanup step. Today `ensureWorktree` in `tools/tillr-drain/drain/stage.go` checks `git status --porcelain --untracked-files=all` only when `spec.RetryCandidate != nil`, and `refuseUnlandedCommit` skips its dirty-tree check whenever the lane's `HEAD` is contained in `BaseSHA` or `trunkRef`. As a result, staging a new run onto an idle trunk-contained lane silently deletes untracked or modified files through `tryReuseWorktree` (`git clean -fd`) or `clearWorktree` (`os.RemoveAll`) — including files that `abandon` intentionally left in place because `.gitignore` hid them from ref preservation.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain ./drain -run 'TestStage|TestLaneDirty|TestAbandon|TestLaneRotation'`
- **Criteria:**
  - **c1:** `ensureWorktree` (`tools/tillr-drain/drain/stage.go`) checks `git status --porcelain --untracked-files=all` on any existing worktree before `tryReuseWorktree` or `clearWorktree` regardless of whether `spec.RetryCandidate` is nil or `HEAD` is contained in `BaseSHA` or `trunkRef`, returning `ReasonLaneUncommittedWork` whenever dirty or untracked paths are not covered by `preservedLaneDirtyCovered`.
  - **c2:** A lane whose uncommitted or untracked files are already covered by `preservedLaneDirtyCovered` continues to stage and reset cleanly without a false `ReasonLaneUncommittedWork` refusal.
  - **c3:** Tests prove that an idle lane at `trunkRef` holding an uncovered untracked or modified file (including a `.gitignore`-hidden file left behind after `abandon`) is refused with `ReasonLaneUncommittedWork` with its file bytes untouched, and `just format` plus `just pack-sync` leave zero drift.

### Task seat-obstacle-policy: Route tested seat obstacles under the owner ruling

When a build worker makes and tests an attempt and ends with `OBSTACLE: seat`, `tools/tillr-drain/drain/obstacle_route.go` and `tools/tillr-drain/internal/policy/seat_escalation.go` currently walk the policy's `escalate` list to a stronger backend before falling back to a design conflict. [`OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5) asks the owner whether to remove `escalate` and send tested `seat` obstacles straight to `design` (Option A), keep automatic escalation (Option B, cancelling this task), or hold the item for operator confirmation before moving it (Option C).

- **Seat:** `build`
- **After:** `delivery-route`
- **Waits on questions:**
  - [`docs/design/tillr-judge-and-lifecycle.md#OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5) — chooses whether a tested seat obstacle routes to the design seat with escalate removed, keeps automatic escalation, or holds for operator confirmation
- **Verify:** `go test -C tools/tillr-drain ./internal/policy ./drain -run 'TestSeat|TestObstacle'`
- **Criteria:**
  - **c1:** `obstacle_route.go`, `tools/tillr-drain/internal/policy/seat_escalation.go`, policy validation, and operator-facing views implement the option ruled in [`OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5) (or this task is marked `Cancelled by ruling` during reconciliation if Option B is chosen), with `just format` and `just pack-sync` leaving zero drift.
