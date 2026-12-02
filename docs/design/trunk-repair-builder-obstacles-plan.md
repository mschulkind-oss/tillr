---
title: "What a builder does on a trunk-repair task when the task text is wrong or the base is red — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
depends-on:
  - trunk-repair-builder-obstacles.md
summary: "Six-task implementation plan (trb1–trb6) for docs/design/trunk-repair-builder-obstacles.md: trunk_repair item metadata and brief swap (trb1), workflow/parallel routeObstacle parity and trunk-obstacle return to builder (trb2), pre-obstacle no-reset rule and mandatory abandonFromBase pre-park preservation (trb3), partial-pass verify acceptance with REMAINING-TESTS: recording (trb4), plus two question-gated tasks for bounded mechanical symbol-name corrections in conflict-answer@v1 (trb5, OQ-TRB1) and concurrent conflict-design answers on distinct BodyRef anchors (trb6, OQ-TRB2)."
vantage:
  status-chip: true
---

# What a builder does on a trunk-repair task when the task text is wrong or the base is red — implementation plan

**Design:** [`trunk-repair-builder-obstacles.md`](./trunk-repair-builder-obstacles.md)
**Design stamped at:** `e11d6c5dc0ede64ddf25037704f892590bc7832f`

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`trb1` through `trb6`), seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-TRB1`](./trunk-repair-builder-obstacles.md#D-TRB1)–[`D-TRB5`](./trunk-repair-builder-obstacles.md#D-TRB5)) translating [Section 8 of the parent design](./trunk-repair-builder-obstacles.md#8-follow-up-build-items). Tasks `trb1` through `trb4` wait on no open question (`Waits on questions: none`) and are immediately dispatchable; tasks `trb5` and `trb6` wait on [`OQ-TRB1`](./trunk-repair-builder-obstacles.md#OQ-TRB1) and [`OQ-TRB2`](./trunk-repair-builder-obstacles.md#OQ-TRB2) respectively.

Sequential `After:` edges (`trb1 -> trb2`, `trb1 -> trb4`, plus independent `trb3`, `trb5`, and `trb6`) keep each landing small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) and avoid concurrent-lane collisions across `tools/tillr-item/`, `tools/tillr-drain/`, and `config/tillr/`.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` (and `trb5` also touches `config/tillr/workflows/`) and must honor four repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new non-test domain `.go` file directly in `tools/tillr-drain/drain/` (place new helper logic in existing `internal/*` packages), keep any `*_bridge.go` or `*_aliases.go` forwarding wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings.
2. **Module boundary (`go-edges`).** [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) imports only `tools/tillr` and must never import `tools/tillr-drain` or `tools/tillr-run`.
3. **Formatting, pack mirror, and `tillrdocs`.** Stage new Go files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md`.
4. **Companion stamp stability.** Tasks `trb1` through `trb6` must **not** edit [`trunk-repair-builder-obstacles.md`](./trunk-repair-builder-obstacles.md), keeping `**Design stamped at:**` valid while sibling tasks sync.

## Tasks

### Task trb1: Add `trunk_repair` item metadata and swap `unprovedBaseNotice` for the trunk-repair brief rule

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item . -run 'TrunkRepair|Request|Sync|Schema' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TrunkRepair|UnprovedBase|Stage' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) adds `trunk_repair INTEGER NOT NULL DEFAULT 0` to `items` (and registers the additive column via `store.RegisterColumn`), and [`tools/tillr-item/item/stored.go`](../../tools/tillr-item/item/stored.go), [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go), and [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) persist, read, and parse `TrunkRepair` (`trunk_repair="true"` on document blocks), defaulting existing items to `false` ([Section 3.1](./trunk-repair-builder-obstacles.md#31-identifying-a-trunk-repair-task-d-trb1), [`D-TRB1`](./trunk-repair-builder-obstacles.md#D-TRB1)).
  - **c2:** [`tools/tillr-item/request.go`](../../tools/tillr-item/request.go) and [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) add `--trunk-repair` on `tillr item request` (`RequestFiling.TrunkRepair`) while preserving `go-edges` ([Section 3.1](./trunk-repair-builder-obstacles.md#31-identifying-a-trunk-repair-task-d-trb1), [`D-TRB1`](./trunk-repair-builder-obstacles.md#D-TRB1)).
  - **c3:** [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) treats an item as a trunk-repair task whenever `IsTrunkFixer(spec.ItemID) || spec.TrunkRepair` (loaded from the stored item), omits `unprovedBaseNotice` and `openTrunkRedNotice`, and emits the trunk-repair builder brief rule stating that `OBSTACLE: trunk` is forbidden, `OBSTACLE: definition` is last-resort only on zero-progress design contradictions, and partial-pass fixes must be committed with remaining tests listed in `REMAINING-TESTS:` ([Section 3.1](./trunk-repair-builder-obstacles.md#31-identifying-a-trunk-repair-task-d-trb1), [Section 3.2](./trunk-repair-builder-obstacles.md#32-allowed-obstacles-versus-commit-what-passes-d-trb2), [`D-TRB1`](./trunk-repair-builder-obstacles.md#D-TRB1), [`D-TRB2`](./trunk-repair-builder-obstacles.md#D-TRB2)).
  - **c4:** Targeted tests in `tools/tillr-item` and `tools/tillr-drain` cover `trunk_repair` schema migration, document-block parsing, `--trunk-repair` filing, brief omission of `Unproved base warning:` on `trunk_repair` items, unchanged briefs on non-repair items, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task trb2: Route workflow and parallel `RESULT: blocked` reports through `routeObstacle` and return `OBSTACLE: trunk` to the builder on trunk-repair tasks

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** trb1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/triage ./drain -run 'RouteObstacle|TrunkRepair|Workflow|Parallel|Obstacle' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go) carries `IsTrunkRepair` on `RouteInput` (populated by [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) from `IsTrunkFixer(itemID) || item.TrunkRepair`), checks `ObstacleTrunk` for trunk-repair tasks **before** the `!IsGeneratedItem && deps.HasRequestWords` early return, and returns `RefusalNoOp` (`returnToWorker`, uncounted) with the explicit trunk-repair refusal detail instructing the builder to keep preserved work, commit passing fixes, and list remaining tests in `REMAINING-TESTS:` ([Section 4](./trunk-repair-builder-obstacles.md#4-who-receives-a-trunk-obstacle-on-a-trunk-repair-task-d-trb3), [`D-TRB3`](./trunk-repair-builder-obstacles.md#D-TRB3)).
  - **c2:** Identical repeat of `OBSTACLE: trunk` on a trunk-repair task escalates under `repeatedEnding` / `generatedBlockRepeat` to `owner` (never `design`), naming the repeated refusal and preserved work ref ([Section 4](./trunk-repair-builder-obstacles.md#4-who-receives-a-trunk-obstacle-on-a-trunk-repair-task-d-trb3), [`D-TRB3`](./trunk-repair-builder-obstacles.md#D-TRB3)).
  - **c3:** [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) and [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go) call `l.routeObstacle` for every `RESULT: blocked` worker node before falling through to `l.reportedBlock`, closing the settlement gap where multi-stage workflows sent `OBSTACLE: trunk` straight to `design` ([Section 4](./trunk-repair-builder-obstacles.md#4-who-receives-a-trunk-obstacle-on-a-trunk-repair-task-d-trb3), [`D-TRB3`](./trunk-repair-builder-obstacles.md#D-TRB3)).
  - **c4:** Targeted tests in `tools/tillr-drain/internal/triage` and `tools/tillr-drain/drain` prove `OBSTACLE: trunk` on a `trunk_repair` item (single-worker, `planned-build@v1`, `build-pieces@v1`, and filed `--trunk-repair` request) emits `RefusalNoOp` back to the builder with zero `item.conflict` rows assigned to `design`, escalates an identical repeat to `owner`, and passes `TestArchitecture`, `just format`, and `just pack-sync`.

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
  - **c1:** [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) (`stageJudge`) and [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) add the trunk-repair partial-pass acceptance rule to the `verify` brief whenever `IsTrunkFixer(itemID) || item.TrunkRepair`: pass the candidate when every touched/fixed test passes, a non-empty subset of failing tests is fixed (or all named tests already pass), no regression or standing repository guard fails, and every unmet named test is accounted for in `REMAINING-TESTS:` with status (`still-failing`, `already-passing`, `moved`, or `other-cause`) and one line of evidence ([Section 6](./trunk-repair-builder-obstacles.md#6-accepting-partial-pass-commits-on-trunk-repair-tasks-d-trb5), [`D-TRB5`](./trunk-repair-builder-obstacles.md#D-TRB5)).
  - **c2:** `tools/tillr-drain` parses any non-empty `REMAINING-TESTS:` section from the builder's report on a trunk-repair task and records it on the run/landing report (and loop report) so subsequent trunk proofs or triage see remaining `still-failing` tests without holding back landed fixes ([Section 6](./trunk-repair-builder-obstacles.md#6-accepting-partial-pass-commits-on-trunk-repair-tasks-d-trb5), [`D-TRB5`](./trunk-repair-builder-obstacles.md#D-TRB5)).
  - **c3:** Targeted tests in `tools/tillr-drain/drain` verify `stageJudge` / `verify` brief rendering for trunk-repair vs ordinary items, `REMAINING-TESTS:` extraction and recording on landing, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task trb5: Apply bounded mechanical `wrong-symbol-or-type` corrections emitted by `conflict-answer@v1`'s `check` stage

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** [`docs/design/trunk-repair-builder-obstacles.md#OQ-TRB1`](./trunk-repair-builder-obstacles.md#OQ-TRB1) — whether read-only `check` in `conflict-answer@v1` may emit mechanical symbol-name corrections applied by `tillr-drain`
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/conflictcheck ./drain -run 'ConflictCheck|Correction' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Built only if the owner approves bounded mechanical corrections under [`OQ-TRB1`](./trunk-repair-builder-obstacles.md#OQ-TRB1) (cancelled if rejected). Extend [`tools/tillr-drain/internal/conflictcheck/conflictcheck.go`](../../tools/tillr-drain/internal/conflictcheck/conflictcheck.go) and [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json) (keeping `check` `access: "read_only"`) to accept an optional `corrections` list in `artifacts/verdict` when every finding is an unambiguous `CategoryWrongSymbolOrType` substitution with an exact unique match in the diff and a live symbol at `head_sha` ([Section 7](./trunk-repair-builder-obstacles.md#7-open-questions)).
  - **c2:** [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) applies validated mechanical replacements only to the candidate's changed `docs/` files as a fixup commit and proceeds to the gate; any structural, non-unique, or non-`docs/` finding still returns to `design` ([Section 7](./trunk-repair-builder-obstacles.md#7-open-questions)).
  - **c3:** Targeted tests cover unambiguous mechanical fixup, refusal/bounce on ambiguous or structural contradictions, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task trb6: Allow concurrent `conflict-design` answers on distinct `BodyRef` anchors within one companion plan

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** [`docs/design/trunk-repair-builder-obstacles.md#OQ-TRB2`](./trunk-repair-builder-obstacles.md#OQ-TRB2) — whether concurrent `conflict-design` answers targeting distinct item blocks in one companion plan may run in parallel
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/pathclaims ./drain -run 'ConflictDocPaths|StaticClaims|Conflict' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Built only if the owner chooses Option B of [`OQ-TRB2`](./trunk-repair-builder-obstacles.md#OQ-TRB2) (cancelled under Option A). Update `ConflictDocPaths` in [`tools/tillr-drain/internal/pathclaims/static.go`](../../tools/tillr-drain/internal/pathclaims/static.go) and `planner.staticClaims` in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) to key `conflict-design` path claims on `<file>#<anchor>` when sibling runs carry distinct `BodyRef` anchors within the same companion plan, keeping whole-file serialization when anchors match or are absent ([Section 7](./trunk-repair-builder-obstacles.md#7-open-questions)).
  - **c2:** Targeted tests in `tools/tillr-drain/internal/pathclaims` and `tools/tillr-drain/drain` verify concurrent dispatch for distinct `BodyRef` anchors, serialization on matching anchors, `TestArchitecture`, `just format`, and `just pack-sync`.
