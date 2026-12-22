---
title: "What a builder does on a trunk-repair task when the task text is wrong or the base is red"
status: accepted
stage: DECIDED
updated: 2026-12-22
tags:
  - tillr
  - drain
  - obstacles
  - trunk-repair
  - conflict
  - design
summary: "Defines the builder obstacle contract for trunk-repair tasks: which obstacles remain open, which task-text or partial-failure discrepancies must be resolved by committing passing fixes and listing remaining tests, why a trunk obstacle on a trunk-repair task returns to the builder rather than the design seat, how uncommitted work is preserved before parking while forbidding pre-obstacle resets, and six single-worker build slices."
next: "Build Task trb2 in trunk-repair-builder-obstacles-plan.md (trb1 built in 6651c684 and retired from active dispatch under D-TRB6; trb3 built in 14658897, trb4 in e512da85 and 1bd378de, trb5 in b012253c; trb6 cancelled under OQ-TRB2 Option A)."
depends-on:
  - landing-principles.md
  - ../reference/tillr-judge-and-lifecycle.md
  - ../reference/tillr-conflict-answer-check.md
  - ../reference/tillr-shared-path-serialization.md
  - tillr-review-rules.md
vantage:
  status-chip: true
---

# What a builder does on a trunk-repair task when the task text is wrong or the base is red

**Status:** 2026-12-22. Partially built on `HEAD`: `trb1` (`D-TRB1`, `D-TRB2` brief rule) landed in `6651c684` (CLI filing moved to `tools/tillr-item/internal/cli/request.go` in `6c1e2e79`) and is retired from active dispatch under [`D-TRB6`](#D-TRB6); `trb3` (`D-TRB4`) landed in `14658897`, `trb4` (`D-TRB5`) in `e512da85` (event-kind contract follow-up `1bd378de`), and `trb5` ([`OQ-TRB1`](#OQ-TRB1)) in `b012253c`; `trb2` (`D-TRB3`, workflow/parallel `routeObstacle` parity and `IsTrunkRepair` routing) remains owed. Decisions [`D-TRB1`](#D-TRB1) through [`D-TRB6`](#D-TRB6) and [`OQ-TRB1`](#OQ-TRB1)–[`OQ-TRB2`](#OQ-TRB2) (pruned on 2026-12-02 under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)) in the [Decision Ledger](#decision-ledger) are designer's decisions, which the owner may overturn. Companion build plan: [`trunk-repair-builder-obstacles-plan.md`](./trunk-repair-builder-obstacles-plan.md) (`trb1` retired under [`D-TRB6`](#D-TRB6), `trb2` owed, `trb3`–`trb5` landed, and `trb6` cancelled under [`OQ-TRB2`](#OQ-TRB2) Option A).

> **In short.** On a trunk-repair task, a red base is the work and stale task prose is normal: a builder must commit every passing fix that leaves the trunk better and list remaining or misattributed tests in its report, rather than stopping to dispute the task text or raising `OBSTACLE: trunk`. Any `trunk` obstacle raised on a trunk-repair task returns to the builder (never to the `design` seat), and every park path preserves uncommitted work while briefs forbid resetting the worktree before an obstacle.

**Why it matters.** Across four trunk-recovery tasks measured on 2026-12-01, builders with most named tests already passing stopped to dispute the task text at 104–140 minutes per dispute, three raised `OBSTACLE: trunk` (which the loop sent to `design`), one ran `git checkout -- .` before parking and lost three fixed tests, one task waited 100 minutes in line behind serialized conflict answers, and three of four conflict answers bounced back for one invented function name each.

**The shape.** Five mechanisms: explicit `trunk_repair` item metadata and brief rules ([Section 3](#3-which-obstacles-a-trunk-repair-builder-may-raise-d-trb1-d-trb2)), routing all workflow/parallel blocked obstacles through `routeObstacle` so `trunk` returns to the builder ([Section 4](#4-who-receives-a-trunk-obstacle-on-a-trunk-repair-task-d-trb3)), a no-reset rule paired with mandatory pre-park work preservation ([Section 5](#5-preserving-uncommitted-work-and-forbidding-pre-obstacle-resets-d-trb4)), partial-pass verifier acceptance ([Section 6](#6-accepting-partial-pass-commits-on-trunk-repair-tasks-d-trb5)), and in-place symbol correction / serialization choices recorded in the [Decision Ledger](#decision-ledger).

**Cost.** One new boolean item attribute (`trunk_repair`), brief and verifier prompt updates, and wiring `routeObstacle` into workflow and parallel settlement paths. No new workflow stage or attempt counter is added.

**Start at [Section 3](#3-which-obstacles-a-trunk-repair-builder-may-raise-d-trb1-d-trb2)** for the trunk-repair obstacle contract, then [Section 4](#4-who-receives-a-trunk-obstacle-on-a-trunk-repair-task-d-trb3) for why `trunk` never goes to `design`.

**Reads with:** [implementation plan](./trunk-repair-builder-obstacles-plan.md) (Tasks `trb1`–`trb5` ready; `trb6` cancelled under [`OQ-TRB2`](#OQ-TRB2)), [Landing principles](./landing-principles.md) (durable rulings checked in [Section 2](#2-governing-principles-and-settled-rulings)), [drain README](../../tools/tillr-drain/README.md) (current `trunk` obstacle and unproved-base contract), [conflict-answer check](../reference/tillr-conflict-answer-check.md) (`conflict-answer@v1`), [shared-path serialization](../reference/tillr-shared-path-serialization.md) (`planner.staticClaims` / `ConflictDocPaths`), and [drain suite trunk recovery](../reference/drain-suite-trunk-recovery.md) (the recovery tasks that produced the 2026-12-01 measurement).

---

## 1. The 2026-12-01 measurement and what the tree does today

Measured on 2026-12-01 across four trunk-recovery tasks (filed from an operator request):

- Builders already had most of their named tests passing, then stopped to dispute the task text. Each dispute cost **104 to 140 minutes**.
- Two of the four disputes were not worth raising: the answer only moved two unrelated tests elsewhere, or the builder could have fixed the remaining tests itself.
- Three of the four raised `OBSTACLE: trunk`, following the builder brief's unproved-base paragraph, and the loop routed those reports to the `design` seat.
- One builder ran `git checkout -- .` before parking and lost three fixed tests.
- Conflict-design answers ran one at a time, so one task waited **100 minutes** in line.
- Three of four conflict answers were bounced back by the answer checker for a single invented function name each.

Five concrete code paths in [`tools/tillr-drain`](../../tools/tillr-drain/) at `2127d3a570d1` explain every observed failure:

1. **Non-fixer trunk-recovery items receive `unprovedBaseNotice`.** In [`stage.go`](../../tools/tillr-drain/drain/stage.go), `unprovedBaseNotice` is omitted only when `IsTrunkFixer(spec.ItemID)` (`fixer-*`) or `IsRemoteSyncItem(spec.ItemID)` holds. Document-backed recovery tasks (such as `item-drain-suite-trunk-recovery-rc*`) and filed trunk-repair requests carry ordinary `item-*` IDs, so their briefs instruct them to report unrelated failing tests as `OBSTACLE: trunk`.
2. **Workflow and parallel `RESULT: blocked` paths bypass `routeObstacle`.** In [`loop.go`](../../tools/tillr-drain/drain/loop.go), single-worker settlement calls `l.routeObstacle` before `l.reportedBlock`. In [`workflow.go`](../../tools/tillr-drain/drain/workflow.go) and [`parallel.go`](../../tools/tillr-drain/drain/parallel.go), a `RESULT: blocked` node (other than `ObstacleDelivery` or `needsCompanionPlanSliceHold`) skips `l.routeObstacle` and calls `l.reportedBlock` directly. In [`blocked.go`](../../tools/tillr-drain/drain/blocked.go), `reportedBlock` saves `item.Conflict{Status: "raised", WaitingOn: "design"}` for any document-backed item (`c.BodyRef != ""`), sending `OBSTACLE: trunk` straight to the `design` seat.
3. **`RouteObstacle` only blocks `ObstacleTrunk` for `fixer-*` and `remote-sync-*`.** Even on the single-worker path, `RouteObstacle` in [`obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go) checks `drainmodel.IsTrunkFixer(in.ItemID)` and `drainmodel.IsRemoteSyncItem(in.ItemID)`, and returns early (`RouteOutcome{}`) for non-generated filed requests (`deps.HasRequestWords`), so non-`fixer-*` trunk-repair items are never told that `trunk` is closed to them.
4. **Nothing forbids a builder from resetting its worktree before parking.** `abandonFromBase` in [`loop.go`](../../tools/tillr-drain/drain/loop.go) calls `preserveWorkFromBase` ([`preserved.go`](../../tools/tillr-drain/internal/lanepool/preserved.go)) *after* the worker exits, which cannot recover edits the worker already wiped with `git checkout -- .`. Neither `ObstacleContract` ([`obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)) nor the brief template forbids a pre-obstacle reset.
5. **Shared-file serialization and read-only answer checking.** `planner.staticClaims` ([`plan.go`](../../tools/tillr-drain/internal/planner/plan.go)) claims `ConflictDocPaths` ([`static.go`](../../tools/tillr-drain/internal/pathclaims/static.go)) at whole-file granularity, so four recovery tasks sharing one companion plan serialize one conflict answer at a time. Meanwhile, `check` in [`conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json) is `access: "read_only"` and emits `verdict: "contradiction"` for any `CategoryWrongSymbolOrType` mismatch ([`conflictcheck.go`](../../tools/tillr-drain/internal/conflictcheck/conflictcheck.go)), forcing another `design` turn and a second `review` pass.

---

## 2. Governing principles and settled rulings

Every mechanism below is checked against [`docs/design/landing-principles.md`](./landing-principles.md) and [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md):

| Principle / ruling | What it requires here |
| :--- | :--- |
| **[§5 Only verdicts charge](./landing-principles.md#5-only-verdicts-charge)** & **[§6 A budget escalates, it does not loop](./landing-principles.md#6-a-budget-escalates-it-does-not-loop)** (`D-JL9`, `D-JL10`) | Returning a forbidden `trunk` obstacle to the builder is uncounted; only an identical repeat escalates (to `owner`, never `design`). No numeric retry counters. |
| **[§13 A held state names a mover that can still act](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)** | A `trunk` obstacle on a trunk-repair task must never park behind `design`, which cannot fix a red trunk. |
| **[§15 Land the smallest functional change](./landing-principles.md#15-land-the-smallest-functional-change)** (owner ruling, 2026-11-21) | A change is not held back because a named case of its request is unmet: what passes and leaves the trunk strictly better lands, and unmet cases follow separately. |
| **[§16 What the operator can settle is settled inside tillr](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)** (owner ruling, 2026-11-21) | Preserving uncommitted work and rejecting invalid `trunk` obstacles happen automatically inside `tillr-drain` without operator intervention. |
| **Drain README `trunk` obstacle contract** ([`README.md`](../../tools/tillr-drain/README.md#a-worker-ends-with-its-commit-or-a-named-obstacle)) | `trunk` obstacles are handled by base/tip replay or trunk-fixer filing, never by the `design` seat; [The commit a new lane starts from](../../tools/tillr-drain/README.md#the-commit-a-new-lane-starts-from) already exempts trunk fixers from the unproved-base warning. |
| **Narrow `review` audit** ([`OQ-RJ4`](./tillr-review-rules.md#decision-ledger)) | `review` performs a narrow fact-and-ledger audit, not a second opinion on design; letting `check` supply mechanical symbol-name fixes is therefore an owner decision ([OQ-TRB1](#OQ-TRB1)). |

---

## 3. Which obstacles a trunk-repair builder may raise (`D-TRB1`, `D-TRB2`)

### 3.1 Identifying a trunk-repair task (`D-TRB1`)

**Trunk-repair task** *(coined here)*: an item whose purpose is repairing failing checks or tests on a red or unproved trunk. An item is a trunk-repair task when either:

1. Its ID is a generated trunk fixer (`drainmodel.IsTrunkFixer(itemID)`, i.e. `fixer-*`), **or**
2. Its stored metadata carries `trunk_repair = true` (`items.trunk_repair INTEGER NOT NULL DEFAULT 0`, declared by `trunk_repair="true"` on a document block or `--trunk-repair` on `tillr item request`).

Existing items without `trunk_repair` default to `false` (`0`), so non-repair items keep their current obstacle contract unchanged. `IsRemoteSyncItem` remains its own separate class.

Staging ([`stage.go`](../../tools/tillr-drain/drain/stage.go)) omits `unprovedBaseNotice` and `openTrunkRedNotice` for every trunk-repair task, and replaces them with the trunk-repair builder rule below.

### 3.2 Allowed obstacles versus commit-what-passes (`D-TRB2`)

On a trunk-repair task, the builder's job is to land passing fixes that leave the trunk strictly better ([§15](./landing-principles.md#15-land-the-smallest-functional-change)), not to litigate stale task prose.

| Situation or obstacle | Builder action on a trunk-repair task | Why |
| :--- | :--- | :--- |
| **Most named tests pass; some remain failing, moved, or belong to another cause** | **Must resolve by committing what passes and listing the rest** in `REMAINING-TESTS:` in the report. Do **not** raise `definition` or `trunk`. | [§15](./landing-principles.md#15-land-the-smallest-functional-change): passing fixes must land instead of waiting 104–140 minutes on a task-text dispute. |
| **Some named tests already pass on the base** | **Must resolve by committing fixes for the tests that were failing** (or ending no-change if every named test already passes) and listing the already-green tests in the report. | Sibling recovery tasks land concurrently on a moving trunk. |
| **Task text misnames a file, helper, or root cause, while the real fix is clear** | **Must resolve by fixing the test(s) and committing**, noting the corrected locator in the report. Do **not** raise `definition`. | A stale pointer in recovery prose is not a design contradiction. |
| **Unrelated tests on the unproved base are red** | **Leave them untouched** and commit the task's passing fixes. Do **not** raise `trunk`. | The base is expected to be red; targeted `-run` verification never runs whole suites. |
| **`OBSTACLE: trunk`** | **Forbidden.** Never raise on a trunk-repair task. | A red base is the task's premise; the loop rejects it back to the builder ([Section 4](#4-who-receives-a-trunk-obstacle-on-a-trunk-repair-task-d-trb3)). |
| **`OBSTACLE: definition`** | **Allowed only as a last resort** when **zero** named tests can be fixed without contradicting a settled design ruling or making an unsettled product-behavior choice. | Prevents disputing minor prose errors while still allowing genuine design contradictions to stop cleanly. |
| **`OBSTACLE: owner`** | **Allowed** when fixing the failure requires a decision only the owner can make. | Matches the standing owner-authority boundary. |
| **`OBSTACLE: access`** | **Allowed** when an external credential, subscription, spending limit, or host setting is missing. | Holds directly for `owner` with no `design` run. |
| **`OBSTACLE: tooling`** | **Allowed** when a tool, runner, or harness binary itself is broken or hung (not a failing test in scope). | Files a defect item so the broken machinery is fixed ([§9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work)). |
| **`OBSTACLE: seat`** | **Allowed** after a genuine attempt with work in the tree shows the task exceeds the model. | Escalates to the next backend on the seat's escalation list. |
| **`OBSTACLE: delivery`** | **Allowed** when the fix belongs in a fork checkout the run was not staged for. | Restages the item onto the named fork. |

**Degenerate cases:**
- If **zero** named tests fail on the base (all already pass), the builder commits nothing and ends with the standard no-change finding (`NO-CHANGE:`) listing the verified passing tests.
- If a builder tries to fix all named tests, gets zero passing fixes, and hits a real contradiction with a settled design doc, `OBSTACLE: definition` remains open with `CRITERIA:`, `EVIDENCE:`, and `DECISIONS:`.

---

## 4. Who receives a `trunk` obstacle on a trunk-repair task (`D-TRB3`)

**Receiver:** **The builder itself** (the worker that raised it).

When a builder on a trunk-repair task (`IsTrunkFixer(itemID) || item.TrunkRepair`) reports `OBSTACLE: trunk`:

1. **First occurrence:** `triage.RouteObstacle` ([`obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go)) refuses the run as `RefusalNoOp` (`returnToWorker`, uncounted under [§5](./landing-principles.md#5-only-verdicts-charge)) with an explicit message: this item is a trunk-repair task, so `trunk` is not an obstacle open to it; unrelated red tests on the base are not blockers; keep any preserved work, commit the passing fixes, and list any remaining tests in `REMAINING-TESTS:`. The builder's lane and session continue (`returned-with-evidence`).
2. **Identical repeat:** If the builder ignores the refusal and repeats the identical `OBSTACLE: trunk` (same producer, cause, and evidence key under `repeatedEnding` / `generatedBlockRepeat`), the loop escalates to the **`owner`** (not `design`), naming the repeated refusal and preserved work ref ([§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop)).
3. **Workflow and parallel parity:** Both [`workflow.go`](../../tools/tillr-drain/drain/workflow.go) and [`parallel.go`](../../tools/tillr-drain/drain/parallel.go) must call `l.routeObstacle` for every `RESULT: blocked` worker node **before** falling through to `l.reportedBlock`. That closes the settlement gap where multi-stage workflows (`planned-build@v1`, `build-pieces@v1`) bypassed `routeObstacle` and sent `OBSTACLE: trunk` directly to `design`. (On a non-repair item, calling `routeObstacle` first also ensures `trunk`, `tooling`, `seat`, and `delivery` obstacles follow the documented [`README.md`](../../tools/tillr-drain/README.md#a-worker-ends-with-its-commit-or-a-named-obstacle) routes instead of falling into `design`.)
4. **Filed trunk-repair requests:** In `RouteObstacle`, the `IsTrunkRepair` check for `ObstacleTrunk` runs **before** the `!IsGeneratedItem && deps.HasRequestWords` early return, so a filed request marked `--trunk-repair` also returns `OBSTACLE: trunk` to its builder rather than parking on an obstacle hold.

**Why this is not the `design` seat:**

1. **Wrong authority and wrong tools.** The `design` seat edits `docs/` to resolve specification contradictions (`definition`) or answer policy questions (`owner`). It cannot run full suites, cannot repair Go code, and has no design ruling to write when a builder complains that the trunk is red on a task created to repair the red trunk.
2. **Violates [§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act).** Sending a `trunk` obstacle to `design` parks the item behind a mover that cannot resolve the underlying red check; the best `design` can do is bounce `NEXT-ACTOR: build` after wasting a full run.
3. **Amplifies contention.** Routing a recovery task's `trunk` obstacle to `design` enters `conflict-answer@v1`, claims the shared companion plan in `planner.staticClaims` (`ConflictDocPaths`), and blocks every sibling recovery task behind a 100-minute serial queue.

---

## 5. Preserving uncommitted work and forbidding pre-obstacle resets (`D-TRB4`)

Losing three fixed tests to `git checkout -- .` before parking happened because the builder tried to leave a clean worktree before reporting `RESULT: blocked`. Two rules eliminate that failure mode:

1. **Builders are forbidden from resetting before an obstacle.** `ObstacleContract` ([`obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)), the brief template's `Report shape` / `Finishing` sections, and [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md#a-worker-ends-with-its-commit-or-a-named-obstacle) explicitly state:
   - Never run `git checkout -- .`, `git restore .`, `git reset --hard`, or `git clean` before raising an obstacle or parking.
   - Leave passing edits in the working tree (or committed on the lane branch) when stopping for an obstacle; the loop preserves them automatically.
2. **The loop must preserve uncommitted work before parking on every exit path.**
   - Every park, hold, obstacle-route, workflow-blocked, and parallel-blocked exit path in [`loop.go`](../../tools/tillr-drain/drain/loop.go), [`workflow.go`](../../tools/tillr-drain/drain/workflow.go), [`parallel.go`](../../tools/tillr-drain/drain/parallel.go), and [`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) must call `abandonFromBase` (which invokes `PreserveWorkFromBase` in [`preserved.go`](../../tools/tillr-drain/internal/lanepool/preserved.go) to write `refs/tillr/preserved/<run-id>` and `drain.work-preserved`) **before** any `resetLane` or worktree release.
   - **Failure path:** If `PreserveWorkFromBase` fails, `abandonFromBase` already calls `retainUnpreserved` and refuses to reset the lane; no park path may bypass `abandonFromBase` to call `resetLane` directly.
   - **Returning to the builder:** When `returnToWorker` refuses a forbidden `trunk` obstacle on a retained session (`retainedWorkerSession != nil`), `abandonFromBase` preserves the snapshot *and* skips `resetLane`, leaving the builder's uncommitted edits live in its worktree. When a fresh lane is staged later (after an obstacle clears), `preservedFacts` cites `refs/tillr/preserved/<run-id>` in `## Facts carried` so the next worker restores the preserved files instead of redoing them.

**What this does not do:** It does not ban `git checkout -- <file>` in the lane `git` shim during normal editing, because a builder legitimately reverts a single broken experiment while iterating. The prohibition targets pre-obstacle worktree wipes, backed by mandatory loop-side preservation on exit.

---

## 6. Accepting partial-pass commits on trunk-repair tasks (`D-TRB5`)

Committing what passes only works if the workflow verifier (`verify` stage) does not refuse the commit for the remaining tests it left out. Under [§15](./landing-principles.md#15-land-the-smallest-functional-change), on a trunk-repair task (`IsTrunkFixer || item.TrunkRepair`):

1. **Structured remaining-tests note.** When a builder commits a partial-pass subset, its report includes a `REMAINING-TESTS:` section listing each unmet named test, its observed status (`still-failing`, `already-passing`, `moved`, or `other-cause`), and one line of evidence.
2. **Verifier acceptance rule.** The `verify` stage brief for a trunk-repair task instructs the evaluator to pass the candidate when:
   - Every test the commit fixes or touches passes;
   - The commit fixes a non-empty subset of the task's failing tests (or proves all named tests already pass);
   - No regression or standing repository guard (`TestArchitecture`, `pack-sync`, `format`, fast checks) fails; and
   - Every unmet named test from the task statement is accounted for in `REMAINING-TESTS:` with evidence (never silently dropped).
3. **What happens to `REMAINING-TESTS:` after landing.** The drain records the non-empty `REMAINING-TESTS:` list on the run/landing report (and logs it on the loop report) so subsequent trunk proofs or follow-up triage pick up any genuinely still-failing test automatically without holding back the landed fixes. Tests marked `already-passing` need no follow-up; tests still failing on trunk are caught by the next trunk proof (`HeavyRunner`) and filed or disabled under the standing proof rules.

---

## 7. Follow-up build items

Each slice below is placed as a task in [`trunk-repair-builder-obstacles-plan.md`](./trunk-repair-builder-obstacles-plan.md), scoped for a single worker, independently verifiable with targeted unit/integration tests, and respects `TestArchitecture` (no new domain `.go` file in `tools/tillr-drain/drain/`) and `just pack-sync`:

| Slice | Title | Primary packages | Depends on |
| :--- | :--- | :--- | :--- |
| **`trb1`** | Add `trunk_repair` item metadata and swap `unprovedBaseNotice` for the trunk-repair brief rule | `tools/tillr-item/schema`, `tools/tillr-item/item`, `tools/tillr-item/internal/cli`, `tools/tillr-drain/drain/stage.go` | Built (`6651c684`, retired under [`D-TRB6`](#D-TRB6)) |
| **`trb2`** | Route workflow and parallel `RESULT: blocked` reports through `routeObstacle` and return `OBSTACLE: trunk` to the builder on trunk-repair tasks | `tools/tillr-drain/internal/triage`, `tools/tillr-drain/drain/{workflow,parallel,obstacle_route}.go` | `trb1` (satisfied on trunk) |
| **`trb3`** | Forbid pre-obstacle worktree resets in briefs and enforce `abandonFromBase` pre-park preservation on every blocked path | `tools/tillr-drain/internal/triage/obstacle.go`, `tools/tillr-drain/drain/{stage,workflow,parallel}.go`, `tools/tillr-drain/README.md` | Built (`14658897`) |
| **`trb4`** | Accept partial-pass commits with `REMAINING-TESTS:` on trunk-repair tasks in `verify` and record remaining tests on landing | `tools/tillr-drain/drain/{judge,node_brief}.go` | Built (`e512da85`, `1bd378de`) |
| **`trb5`** | Apply bounded mechanical `wrong-symbol-or-type` corrections emitted by `conflict-answer@v1`'s `check` stage | `tools/tillr-drain/internal/conflictcheck`, `config/tillr/workflows/conflict-answer@v1.json`, `tools/tillr-drain/drain/` | Built (`b012253c`; [`OQ-TRB1`](#OQ-TRB1)) |
| **`trb6`** | Allow concurrent `conflict-design` answers on distinct `BodyRef` anchors within one companion plan | `tools/tillr-drain/internal/pathclaims`, `tools/tillr-drain/internal/planner/plan.go` | Cancelled ([OQ-TRB2](#OQ-TRB2), Option A) |

**What done looks like (observable outcomes):**
- A trunk-repair item's brief contains no `Unproved base warning:` and states both the commit-what-passes rule and the no-reset rule.
- Raising `OBSTACLE: trunk` from a trunk-repair task (single-worker, `planned-build@v1`, or `build-pieces@v1`) emits `RefusalNoOp` back to the builder with zero `item.conflict` rows assigned to `design`, and preserves uncommitted edits under `refs/tillr/preserved/<run-id>` (retaining them live on the resumed lane).
- A trunk-repair builder that commits passing fixes for a subset of named tests and lists the remaining tests in `REMAINING-TESTS:` passes `verify` and lands.

---

## Decision Ledger

Every `D-TRB*` row below is a **designer's decision** (`D-TRB1`–`D-TRB5` from the 2026-12-01 operator request; `D-TRB6` from the 2026-12-22 conflict reconciliation) that the owner may overturn.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TRB1"></a>[`D-TRB1`](#D-TRB1) | **Designer's decision (from operator request, the owner may overturn this):** Identify trunk-repair tasks explicitly via `IsTrunkFixer(itemID)` or `items.trunk_repair = 1` (`trunk_repair="true"` on a block or `--trunk-repair` on `tillr item request`), and omit `unprovedBaseNotice` and `openTrunkRedNotice` from their briefs. Rejected: inferring trunk-repair status from item title or ID substrings. | 2026-12-01 | [Section 3.1](#31-identifying-a-trunk-repair-task-d-trb1) | Built (`6651c684`; CLI path moved in `6c1e2e79`) |
| <a id="D-TRB2"></a>[`D-TRB2`](#D-TRB2) | **Designer's decision (from operator request, the owner may overturn this):** On trunk-repair tasks, forbid `OBSTACLE: trunk`, narrow `OBSTACLE: definition` to zero-progress design contradictions, keep `owner`/`access`/`tooling`/`seat`/`delivery` open, and require builders to resolve partial failures, already-green tests, and stale task locators by committing what passes and listing the rest in `REMAINING-TESTS:`. Rejected: allowing `definition` disputes whenever any single named test is misdescribed. | 2026-12-01 | [Section 3.2](#32-allowed-obstacles-versus-commit-what-passes-d-trb2) | Built (`6651c684`) |
| <a id="D-TRB3"></a>[`D-TRB3`](#D-TRB3) | **Designer's decision (from operator request, the owner may overturn this):** Route all workflow and parallel `RESULT: blocked` reports through `routeObstacle` before `reportedBlock`, and return `OBSTACLE: trunk` on any trunk-repair task (`IsTrunkFixer` or `trunk_repair`) back to the builder via uncounted `RefusalNoOp` (escalating only an identical repeat to `owner`, never `design`). Rejected: routing `OBSTACLE: trunk` to `design` or holding a filed trunk-repair request on an obstacle hold. | 2026-12-01 | [Section 4](#4-who-receives-a-trunk-obstacle-on-a-trunk-repair-task-d-trb3) | - |
| <a id="D-TRB4"></a>[`D-TRB4`](#D-TRB4) | **Designer's decision (from operator request, the owner may overturn this):** Forbid destructive worktree resets (`git checkout -- .`, `git restore .`, `git reset --hard`, `git clean`) before raising an obstacle in `ObstacleContract`, brief templates, and `tools/tillr-drain/README.md`, and require every park/blocked exit path to preserve uncommitted work via `abandonFromBase` / `PreserveWorkFromBase` before any lane reset (retaining the lane intact on same-session returns). Rejected: banning `git checkout` in the lane shim during normal editing. | 2026-12-01 | [Section 5](#5-preserving-uncommitted-work-and-forbidding-pre-obstacle-resets-d-trb4) | Built (`14658897`) |
| <a id="D-TRB5"></a>[`D-TRB5`](#D-TRB5) | **Designer's decision (from operator request, the owner may overturn this):** Allow `verify` on trunk-repair tasks to pass a partial-pass commit that fixes a non-empty subset of failing tests with zero regressions and accounts for every unmet named test in `REMAINING-TESTS:`, recording remaining tests on the run/landing report for follow-up. Rejected: refusing passing trunk-repair fixes because a secondary test in the task text remained unmet. | 2026-12-01 | [Section 6](#6-accepting-partial-pass-commits-on-trunk-repair-tasks-d-trb5) | Built (`e512da85`, `1bd378de`) |
| <a id="D-TRB6"></a>[`D-TRB6`](#D-TRB6) | **Designer's decision; the owner may overturn this.** Retire companion-plan task `trb1` (`item-trunk-repair-builder-obstacles-trb1`) from active dispatch in [`trunk-repair-builder-obstacles-plan.md`](./trunk-repair-builder-obstacles-plan.md#task-trb1-add-trunk_repair-item-metadata-and-swap-unprovedbasenotice-for-the-trunk-repair-brief-rule) via `- **Cancelled by ruling:**` because all four criteria (`c1`–`c4`) for `trunk_repair` item metadata, `--trunk-repair` filing, and the trunk-repair builder brief rule already landed on trunk in `6651c684` (with `tillr item request` CLI flag wiring later moved to `tools/tillr-item/internal/cli/request.go` in `6c1e2e79`), answering `conflict-run-item-trunk-repair-builder-obstacles-trb1-a1-n1` without dispatching a no-op build. **Rejected:** leaving `trb1` uncancelled under `## Tasks`, which re-queues a no-op build whenever the store syncs fresh, or deleting the `### Task trb1` heading, which drops the task's identity from the plan. | 2026-12-22, designer | [Section 3.1](#31-identifying-a-trunk-repair-task-d-trb1), [Section 3.2](#32-allowed-obstacles-versus-commit-what-passes-d-trb2), [Section 7](#7-follow-up-build-items) | Built (`6651c684`; CLI path moved in `6c1e2e79`) |
| <a id="OQ-TRB1"></a>[`OQ-TRB1`](#OQ-TRB1) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - standard conflict-check engineering; owner may overturn).** Allow `conflict-answer@v1`'s read-only `check` stage to emit bounded mechanical `wrong-symbol-or-type` substitutions applied by `tillr-drain` on the candidate's changed `docs/` files while keeping review read-only. | 2026-12-02, designer | [Section 7](#7-follow-up-build-items) | Built (`b012253c`) |
| <a id="OQ-TRB2"></a>[`OQ-TRB2`](#OQ-TRB2) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - standard serialization engineering; owner may overturn).** Keep whole-file serialization for `conflict-design` answers for now and let the trunk-repair obstacle contract eliminate unnecessary disputes first (Option A; `trb6` deferred). | 2026-12-02, designer | [Section 7](#7-follow-up-build-items) | `trb6` deferred |
