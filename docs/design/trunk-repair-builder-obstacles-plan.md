---
title: "What a builder does on a trunk-repair task when the task text is wrong or the base is red - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - trunk-repair-builder-obstacles.md
summary: "Implementation plan (trb1–trb6) for docs/design/trunk-repair-builder-obstacles.md: trunk_repair item metadata and brief swap (trb1, built and retired), trunk-repair-aware obstacle routing (trb2, call parity built in 5c4477ef and remainder owed), no-reset/preservation (trb3, built), partial-pass REMAINING-TESTS recording (trb4, built), mechanical conflict-answer symbol correction (trb5, built), and conflict-design concurrency (trb6, cancelled because pre-dispatch shared-path holds were removed)."
vantage:
  status-chip: true
---

# What a builder does on a trunk-repair task when the task text is wrong or the base is red - implementation plan

**Design:** [`trunk-repair-builder-obstacles.md`](./trunk-repair-builder-obstacles.md)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`trb1` through `trb6`), seat, dependency edge, verification command, cancellation reconciliation, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-TRB1`](./trunk-repair-builder-obstacles.md#D-TRB1)–[`D-TRB6`](./trunk-repair-builder-obstacles.md#D-TRB6), [`OQ-TRB1`](./trunk-repair-builder-obstacles.md#OQ-TRB1), [`OQ-TRB2`](./trunk-repair-builder-obstacles.md#OQ-TRB2)) translating [Section 7 of the parent design](./trunk-repair-builder-obstacles.md#7-follow-up-build-items). Task `trb1` landed in `6651c684` and is retired from active dispatch under [`D-TRB6`](./trunk-repair-builder-obstacles.md#D-TRB6); tasks `trb3` (`14658897`), `trb4` (`e512da85`, `1bd378de`), and `trb5` (`b012253c`, unblocked by [`OQ-TRB1`](./trunk-repair-builder-obstacles.md#OQ-TRB1)) have also landed on trunk. Workflow/parallel `routeObstacle` call parity for `trb2` landed in `5c4477ef`; `trb2` still owes `trunk_repair`-aware routing, direct repeat escalation to whale (owner only without a whale), and its focused proof. Task `trb6` remains cancelled under [`OQ-TRB2`](./trunk-repair-builder-obstacles.md#OQ-TRB2) because `f2217ef5` removed the pre-dispatch `shared-path-held` mechanism it was meant to change.

Sequential `After:` edges (`trb1 -> trb2`, `trb1 -> trb4`, plus independent `trb3`, `trb5`, and `trb6`) keep each landing small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) and avoid concurrent-lane collisions across `tools/tillr-item/`, `tools/tillr-drain/`, and `config/tillr/`.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` (and `trb5` also touches `config/tillr/workflows/`) and must honor four repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new non-test domain `.go` file directly in `tools/tillr-drain/drain/` (place new helper logic in existing `internal/*` packages), keep any `*_bridge.go` or `*_aliases.go` forwarding wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings.
2. **Module boundary (`go-edges`).** [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) imports only `tools/tillr` and must never import `tools/tillr-drain` or `tools/tillr-run`.
3. **Formatting, pack mirror, and `tillrdocs`.** Stage new Go files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md`.
4. **Design reconciliation.** Companion plans are implementation advice, not a blob-stamp chain. A build slice should edit the parent design only when the tree proves a settled design fact wrong; ordinary task execution and plan-status updates do not require or create a restamp.

## Tasks

### Task trb1: Add `trunk_repair` item metadata and swap `unprovedBaseNotice` for the trunk-repair brief rule

Already implemented and verified on trunk (landed in `6651c684`, `feat(tillr-item,tillr-drain): add trunk_repair item metadata and brief rule`, with `tillr item request` CLI flag wiring later relocated from `tools/tillr-item/request.go` to [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) in `6c1e2e79`). Retired from active dispatch via designer reconciliation in response to `conflict-run-item-trunk-repair-builder-obstacles-trb1-a1-n1` so no no-op build is dispatched.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Cancelled by ruling:** `docs/design/trunk-repair-builder-obstacles.md#D-TRB6` — designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): all four criteria (`c1`–`c4`) already landed on trunk in `6651c684` (with `tillr item request` CLI flag wiring later moved to `tools/tillr-item/internal/cli/request.go` in `6c1e2e79`), leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item . -run 'TrunkRepair|Request|Sync|Schema' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TrunkRepair|UnprovedBase|Stage' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Satisfied on trunk (`6651c684`): [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) (imported for registration by [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go)) defines `trunk_repair INTEGER NOT NULL DEFAULT 0` on `items` and registers the additive column via `store.RegisterColumn("item", "items", "trunk_repair", "INTEGER NOT NULL DEFAULT 0")`; `itemPayload.TrunkRepair` in [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), `readTrunkRepair` in [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) (called by [`tools/tillr-item/item/stored.go`](../../tools/tillr-item/item/stored.go)), document-block `trunk_repair` parsing in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go), and companion-plan `TrunkRepair` parsing in [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) persist, read, and parse `TrunkRepair`, defaulting existing items to `false` ([Section 3.1](./trunk-repair-builder-obstacles.md#31-identifying-a-trunk-repair-task-d-trb1), [`D-TRB1`](./trunk-repair-builder-obstacles.md#D-TRB1)).
  - **c2:** Satisfied on trunk (`6651c684`; CLI package refactored in `6c1e2e79`): [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) (relocated from `tools/tillr-item/request.go`) and `RequestFiling.TrunkRepair` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) add `--trunk-repair` on `tillr item request` while preserving `go-edges` ([Section 3.1](./trunk-repair-builder-obstacles.md#31-identifying-a-trunk-repair-task-d-trb1), [`D-TRB1`](./trunk-repair-builder-obstacles.md#D-TRB1)).
  - **c3:** Satisfied on trunk (`6651c684`): [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) (reading `StagedItem.TrunkRepair` from [`tools/tillr-drain/internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go) into `StageSpec.TrunkRepair`) treats an item as a trunk-repair task whenever `IsTrunkFixer(spec.ItemID) || spec.TrunkRepair`, omits the unproved-base warning (`scopedUnprovedBaseNotice`, delegating to `ScopedUnprovedBaseNotice` / `UnprovedBaseNotice` in [`tools/tillr-drain/internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go)) and `openTrunkRedNotice`, and emits `trunkRepairBriefRule` stating that `OBSTACLE: trunk` is forbidden, `OBSTACLE: definition` is last-resort only on zero-progress design contradictions, and partial-pass fixes must be committed with remaining tests listed in `REMAINING-TESTS:` ([Section 3.1](./trunk-repair-builder-obstacles.md#31-identifying-a-trunk-repair-task-d-trb1), [Section 3.2](./trunk-repair-builder-obstacles.md#32-allowed-obstacles-versus-commit-what-passes-d-trb2), [`D-TRB1`](./trunk-repair-builder-obstacles.md#D-TRB1), [`D-TRB2`](./trunk-repair-builder-obstacles.md#D-TRB2)).
  - **c4:** Satisfied on trunk (`6651c684`): `TestTrunkRepairSchemaMigrationDefaultsExistingToFalse`, `TestTrunkRepairSyncParsesAndPersistsBlockAttribute`, and `TestCompanionPlanSyncPersistsAndValidatesTrunkRepair` in [`tools/tillr-item/item/trunk_repair_test.go`](../../tools/tillr-item/item/trunk_repair_test.go), `TestTrunkRepairRequestAndApply` in [`tools/tillr-item/trunk_repair_test.go`](../../tools/tillr-item/trunk_repair_test.go), and `TestTrunkRepairBriefOmitsUnprovedBaseAndEmitsRule` in [`tools/tillr-drain/drain/trunk_repair_brief_test.go`](../../tools/tillr-drain/drain/trunk_repair_brief_test.go) cover `trunk_repair` schema migration, document-block and companion-plan parsing, `--trunk-repair` filing, brief omission of `Unproved base warning:` on `trunk_repair` items, and unchanged briefs on non-repair items, with pack mirrors synced under `yolo-packs/tillr/files/local/share/tillr/`.

### Task trb2: Finish trunk-repair-aware `OBSTACLE: trunk` routing and prove every settlement path

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** trb1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/triage ./drain -run 'RouteObstacle|TrunkRepair|Workflow|Parallel|Obstacle' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go) carries `IsTrunkRepair` on `RouteInput` (populated by [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) from `IsTrunkFixer(itemID) || item.TrunkRepair`), checks `ObstacleTrunk` for trunk-repair tasks **before** the `!IsGeneratedItem && deps.HasRequestWords` early return, and returns `RefusalNoOp` (`returnToWorker`, uncounted) with the explicit trunk-repair refusal detail instructing the builder to keep preserved work, commit passing fixes, and list remaining tests in `REMAINING-TESTS:` ([Section 4](./trunk-repair-builder-obstacles.md#4-who-receives-a-trunk-obstacle-on-a-trunk-repair-task-d-trb3), [`D-TRB3`](./trunk-repair-builder-obstacles.md#D-TRB3)).
  - **c2:** An identical repeat of `OBSTACLE: trunk` on a trunk-repair task bypasses the generic repeated-ending `design` route and escalates to the attached whale, or to the owner only when no whale is active, naming the repeated refusal and preserved work ref ([Section 4](./trunk-repair-builder-obstacles.md#4-who-receives-a-trunk-obstacle-on-a-trunk-repair-task-d-trb3), [`D-TRB3`](./trunk-repair-builder-obstacles.md#D-TRB3), [operating ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner)).
  - **c3:** Satisfied on trunk (`5c4477ef`): workflow settlement in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), including each parallel writer in [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go), calls `l.routeObstacle` for a stated blocked worker node before falling through to `l.reportedBlock`; keep that regression coverage while finishing the trunk-repair-specific route ([Section 4](./trunk-repair-builder-obstacles.md#4-who-receives-a-trunk-obstacle-on-a-trunk-repair-task-d-trb3), [`D-TRB3`](./trunk-repair-builder-obstacles.md#D-TRB3)).
  - **c4:** Targeted tests in `tools/tillr-drain/internal/triage` and `tools/tillr-drain/drain` prove `OBSTACLE: trunk` on a `trunk_repair` item (single-worker, `planned-build@v1`, parallel writer/`build-pieces@v1`, and filed `--trunk-repair` request) emits `RefusalNoOp` back to the builder with zero `item.conflict` rows assigned to `design`, escalates an identical repeat to whale/owner, and passes `TestArchitecture`, formatting, and pack-sync.

### Task trb3: Forbid pre-obstacle worktree resets in briefs and enforce `abandonFromBase` pre-park preservation on every blocked path

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/triage ./drain -run 'Obstacle|Preserve|Abandon|Workflow|Parallel' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `ObstacleContract` in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go), the brief template in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), and [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md#a-worker-ends-with-its-commit-or-a-named-obstacle) explicitly forbid running `git checkout -- .`, `git restore .`, `git reset --hard`, or `git clean` before raising an obstacle or parking, instructing workers to leave passing edits in the working tree for automatic preservation ([Section 5](./trunk-repair-builder-obstacles.md#5-preserving-uncommitted-work-and-forbidding-pre-obstacle-resets-d-trb4), [`D-TRB4`](./trunk-repair-builder-obstacles.md#D-TRB4)).
  - **c2:** Every park, hold, obstacle-route, workflow-blocked, and parallel-blocked exit path in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go), and [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) calls `abandonFromBase` (invoking `PreserveWorkFromBase` in [`tools/tillr-drain/internal/lanepool/preserved.go`](../../tools/tillr-drain/internal/lanepool/preserved.go) and retaining the lane via `retainUnpreserved` on preservation failure) before any `resetLane` or worktree release, while leaving uncommitted edits live on same-session `returnToWorker` returns (`retainedWorkerSession != nil`) ([Section 5](./trunk-repair-builder-obstacles.md#5-preserving-uncommitted-work-and-forbidding-pre-obstacle-resets-d-trb4), [`D-TRB4`](./trunk-repair-builder-obstacles.md#D-TRB4)).
  - **c3:** Targeted tests verify the no-reset text in staged briefs and `ObstacleContract`, verify `refs/tillr/preserved/<run-id>` is recorded on workflow/parallel blocked exits and live edits stay intact on retained-session returns, and pass `TestArchitecture`, `just format`, and `just pack-sync`.

### Task trb4: Accept partial-pass commits with `REMAINING-TESTS:` on trunk-repair tasks in `verify` and record remaining tests on landing

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** trb1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Judge|Verify|RemainingTests|TrunkRepair' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) (`stageJudge`) and [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) add the trunk-repair partial-pass acceptance rule to the `verify` brief whenever `IsTrunkFixer(itemID) || item.TrunkRepair`: pass the candidate when every touched/fixed test passes, a non-empty subset of failing tests is fixed (or all named tests already pass), no regression or standing repository guard fails, and every unmet named test is accounted for in `REMAINING-TESTS:` with status (`still-failing`, `already-passing`, `moved`, or `other-cause`) and one line of evidence. This rule does not implement or widen the separate, designed-but-unbuilt `accept-partial` judge outcome ([Section 6](./trunk-repair-builder-obstacles.md#6-accepting-partial-pass-commits-on-trunk-repair-tasks-d-trb5), [`D-TRB5`](./trunk-repair-builder-obstacles.md#D-TRB5), [`D-JL42`](../reference/tillr-judge-and-lifecycle.md#23-accepting-part-of-a-candidate-accept-partial-d-jl42)).
  - **c2:** `tools/tillr-drain` parses any non-empty `REMAINING-TESTS:` section from the builder's report on a trunk-repair task and records it on the run/landing report (and loop report) so subsequent trunk proofs or triage see remaining `still-failing` tests without holding back landed fixes ([Section 6](./trunk-repair-builder-obstacles.md#6-accepting-partial-pass-commits-on-trunk-repair-tasks-d-trb5), [`D-TRB5`](./trunk-repair-builder-obstacles.md#D-TRB5)).
  - **c3:** Targeted tests in `tools/tillr-drain/drain` verify `stageJudge` / `verify` brief rendering for trunk-repair vs ordinary items, `REMAINING-TESTS:` extraction and recording on landing, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task trb5: Apply bounded mechanical `wrong-symbol-or-type` corrections emitted by `conflict-answer@v1`'s `check` stage

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/conflictcheck ./drain -run 'ConflictCheck|Correction' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Extend [`tools/tillr-drain/internal/conflictcheck/conflictcheck.go`](../../tools/tillr-drain/internal/conflictcheck/conflictcheck.go) and [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json) (keeping `check` `access: "read_only"`) to accept an optional `corrections` list in `artifacts/verdict` when every finding is an unambiguous `CategoryWrongSymbolOrType` substitution with an exact unique match in the diff and a live symbol at `head_sha` ([`OQ-TRB1`](./trunk-repair-builder-obstacles.md#OQ-TRB1)).
  - **c2:** [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) applies validated mechanical replacements only to the candidate's changed `docs/` files as a fixup commit and proceeds to the gate; any structural, non-unique, or non-`docs/` finding still returns to `design` ([`OQ-TRB1`](./trunk-repair-builder-obstacles.md#OQ-TRB1)).
  - **c3:** Targeted tests cover unambiguous mechanical fixup, refusal/bounce on ambiguous or structural contradictions, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task trb6: Allow concurrent `conflict-design` answers on distinct `BodyRef` anchors within one companion plan

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Cancelled by ruling:** [`docs/design/trunk-repair-builder-obstacles.md#OQ-TRB2`](./trunk-repair-builder-obstacles.md#OQ-TRB2) - designer's reconciled decision (2026-12-22): retain the cancellation; `f2217ef5` removed the pre-dispatch shared-path hold that made this concurrency slice necessary, so any newly measured bottleneck belongs to the shared-path design.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/pathclaims ./drain -run 'ConflictDocPaths|StaticClaims|Conflict' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Cancelled under reconciled [`OQ-TRB2`](./trunk-repair-builder-obstacles.md#OQ-TRB2). `ConflictDocPaths` and `planner.staticClaims` may continue to supply whole-file claim/diagnostic metadata, but the pre-dispatch hold was removed in `f2217ef5`; this task requires no code change.
  - **c2:** Targeted tests in `tools/tillr-drain/internal/pathclaims` and `tools/tillr-drain/drain` continue to pass unchanged.
