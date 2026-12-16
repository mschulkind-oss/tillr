---
title: "Skip gate and judge-fresh when a build run exits with stated_ending=objection"
status: accepted
stage: BUILT
stage-since: 2026-12-16
updated: 2026-12-16
tags:
  - tillr
  - drain
  - stated-ending
  - obstacles
  - design
summary: "Short-circuits writer runs whose structured stated_ending.cause is objection before candidate intake, the verification gate, and judge-fresh in both Loop.settle and Loop.settleNodeFormat, routing directly via Loop.routeObstacle or Loop.reportedBlock while preserving working-method matching and pinned branch commits. Built on main in 5c4477ef."
depends-on:
  - tillr-graph-is-the-path.md
  - ../reference/tillr-judge-and-lifecycle.md
  - ../reference/tillr-working-methods.md
vantage:
  status-chip: true
---

# Skip gate and `judge-fresh` when a build run exits with `stated_ending=objection`

**Status:** 2026-12-16. Built on `main` in `5c4477ef` and verified against `144b050ed5f0` (originally decided and surveyed against `ae50f358d397` on 2026-12-11). [`D-SO1`](#D-SO1) through [`D-SO4`](#D-SO4) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from filed request `TILLR-80` and the existing [`tools/tillr-drain`](../../tools/tillr-drain/) settlement contract), not owner rulings; the owner may overturn any of them. The single implementation slice (`so1`) in [`skip-gate-on-objection-ending-plan.md`](./skip-gate-on-objection-ending-plan.md) landed in `5c4477ef`.

> **In short.** Before `5c4477ef`, when a build run exited `0` with a structured **stated ending** (`run.StatedEnding`, the adapter-produced `ending.json` record defined in [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md)) whose `cause` was `"objection"`, `tillr-drain` relied on footer parsing (`reportFooter(log)`), `workerEndingProblem(log)`, and `parseObstacle(log)` inside `Loop.settle` and `Loop.settleNodeFormat`. Whenever `workerEndingProblem(log)` reported an incomplete footer or `footer` did not match `"blocked"`, the run fell through into **candidate intake** (treating the lane's branch commit as a candidate to verify), ran the **gate** (the repository's deterministic check suite in [`tillr-judge-and-lifecycle.md`](../reference/tillr-judge-and-lifecycle.md)), and dispatched **`judge-fresh`** (the fresh post-gate review run in `Loop.postGateReview`) even though the worker already objected. Adding pure helpers (`ObjectionFromRecord` and `ObjectionInfo.MinimalObstacle`) in `tools/tillr-drain/internal/statedending` and checking `record.StatedEnding.Cause == "objection"` unconditionally before candidate intake in both `Loop.settle` and `Loop.settleNodeFormat` guarantees objected writer runs never reach `Loop.verify` or `Loop.postGateReview`, while preserving loop-level `Loop.routeObstacle` routing and [working-method matching](../reference/tillr-working-methods.md) (checking `OBSTACLE: tooling` against unseen recorded working methods in `.tillr/state.db` before filing a `defect-*` hold).

**Why it matters.** In `seatbench`, a build run exited `0` with `stated_ending.cause=objection` (`RESULT: blocked`, `OBSTACLE: tooling`), yet `tillr-drain` still ran the gate (12.5s) and dispatched `judge-fresh` (333s, 2.34M tokens) only for the judge to also return `objection`. Burning gate wall time and millions of judge tokens on an already-objected build run wastes quota, slows the drain, and violates the stated-ending contract in [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md).

**The shape.** Add pure objection-inspection and obstacle-synthesis helpers (`ObjectionFromRecord`, `ObjectionInfo.MinimalObstacle`) in [`tools/tillr-drain/internal/statedending/ending.go`](../../tools/tillr-drain/internal/statedending/ending.go) (no new `.go` file under `drain/` and no new `Loop` fields or mutexes), wire them through shared `statedObstacle` in [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) as an unconditional pre-candidate-intake short-circuit in both `Loop.settle` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)) and `Loop.settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), fill missing kind-required fields from `stated_ending.evidence` when `parseObstacle(log)` is incomplete so `Loop.routeObstacle` and `Loop.reportedBlock` execute cleanly, add regression tests under `tools/tillr-drain/internal/statedending/` and `tools/tillr-drain/drain/`, and sync the **pack mirror** (the copy of `tools/tillr*` under [`yolo-packs/tillr/`](../../yolo-packs/tillr/) maintained by `just pack-sync`).

**Cost.** One small pure helper pair in existing `tools/tillr-drain/internal/statedending/ending.go`, two targeted short-circuit call sites in existing `tools/tillr-drain/drain/loop.go` and `tools/tillr-drain/drain/workflow.go` sharing `statedObstacle` in `tools/tillr-drain/drain/obstacle_route.go`, focused unit and settlement regression tests, and a `just pack-sync` mirror update. Zero new Go files in `tools/tillr-drain/drain/` and zero changes to `struct Loop`.

**Start at [Section 2](#2-unconditional-objection-short-circuit-and-routing-d-so1d-so3):** the exact helper contract, how `Loop.settle` and `Loop.settleNodeFormat` short-circuit before candidate intake, and how each `next_actor` / obstacle kind routes without re-introducing raw log-tail fallbacks.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), filed request `TILLR-80` and the existing stated-ending and obstacle-routing contracts settle every behavioral boundary; designer's decisions [`D-SO1`](#D-SO1)–[`D-SO4`](#D-SO4) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./skip-gate-on-objection-ending-plan.md) (`so1` implementation slice), [The graph is the path](./tillr-graph-is-the-path.md), [The judge and the item lifecycle](../reference/tillr-judge-and-lifecycle.md), and [Working methods](../reference/tillr-working-methods.md).

---

## 1. Diagnosis

Verified at design time on `ae50f358d397` (2026-12-11, prior to `5c4477ef`) across [`tools/tillr-run/run/ending_record.go`](../../tools/tillr-run/run/ending_record.go), [`tools/tillr-drain/internal/statedending/ending.go`](../../tools/tillr-drain/internal/statedending/ending.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), and [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go):

1. **Structured `run.StatedEnding` already records `cause == "objection"` at exit.** `run.ResolveStatedEnding` in [`tools/tillr-run/run/ending_record.go`](../../tools/tillr-run/run/ending_record.go) populates `record.StatedEnding` (`Cause`, `NextActor`, `Evidence`, `Source`, `ReopenAt`) from structured adapter outputs when a run exits normally.
2. **`Loop.settle` gates blocked short-circuiting on `footer` and `endingNote == ""`.** In [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), `Loop.settle` evaluates `workerEndingProblem(log)` when `contract` is true. If `workerEndingProblem(log)` flags an incomplete obstacle field (setting `endingNote != ""`), or if `footer` was not parsed as `"blocked"` despite `record.StatedEnding.Cause == "objection"`, both the `contract` obstacle branch (`Loop.routeObstacle`) and the fallback blocked branch (`(!contract || endingNote == "")`) are skipped. Execution falls through to candidate intake (`headSHA != baseSHA`), runs `Loop.verify` (the gate), and dispatches `Loop.postGateReview` (`judge-fresh`).
3. **`Loop.settleNodeFormat` checks `footer` and `parseObstacle(log)`, not `rec.StatedEnding`.** In [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), `Loop.settleNodeFormat` inspects `footer == "blocked"` and `parseObstacle(log)` without checking `rec.StatedEnding`. When a writer node in a multi-stage or implicit workflow exits with `rec.StatedEnding.Cause == "objection"` and a branch commit or incomplete footer, `settleNodeFormat` can treat the run as a normal candidate or return `(false, nil)` into `Loop.settle`'s candidate-intake path.
4. **`Loop.routeObstacle` owns tooling, trunk, and delivery routing.** In [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), `Loop.routeObstacle` runs [working-method matching](../reference/tillr-working-methods.md) (`checkToolingObstacleMethod`) for `ObstacleTooling` and delegates `ObstacleDelivery`, `ObstacleTrunk`, and `ObstacleTooling` to `triage.RouteObstacle`, returning `handled == false` for `ObstacleDefinition`, `ObstacleOwner`, `ObstacleAccess`, and `ObstacleSeat` so `Loop.reportedBlock` handles those.

---

## 2. Unconditional objection short-circuit and routing (`D-SO1`–`D-SO3`)

### 2.1 Short-circuit `stated_ending.cause == "objection"` before candidate intake (`D-SO1`)

Add a pure helper in [`tools/tillr-drain/internal/statedending/ending.go`](../../tools/tillr-drain/internal/statedending/ending.go) (for example, `ObjectionFromRecord(rec run.Record) (ObjectionInfo, bool)`) that inspects `rec.StatedEnding` and returns `true` whenever `rec.StatedEnding != nil && rec.StatedEnding.Cause == "objection"`.

Invoke this helper in both `Loop.settle` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)) and `Loop.settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) **before** candidate intake, fence-escape candidate counting, `Loop.verify`, and `Loop.postGateReview`:
- When `ObjectionFromRecord(record)` is true on a writer/build run (excluding `conflict-answer@v1` design runs with `BlockConflict != nil` that have their own `NEXT-ACTOR` / owner-question commit settlement contract, and excluding exception runs handled earlier by `ClassifyAttempt`), the run **never** falls through to candidate intake, the gate (`Loop.verify`), or `judge-fresh` (`Loop.postGateReview`), even if the worker left a commit on the lane branch or emitted incomplete obstacle footer fields.
- When `ObjectionFromRecord(record)` is false (for example, `cause == "submitted"`, `cause == "missing-output"`, or `record.StatedEnding == nil`), existing settlement paths remain unchanged.

- **Rejected alternative:** Keeping candidate intake as the default whenever `workerEndingProblem(log)` is non-empty or a branch commit exists, and relying on `judge-fresh` to detect that the worker objected. Rejected because that is the exact `seatbench` failure mode (12.5s gate + 333s / 2.34M tokens of `judge-fresh` on an objected run) and contradicts [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md)'s rule that a run's stated ending governs settlement.

### 2.2 Route objected runs via `Loop.routeObstacle` and `Loop.reportedBlock` (`D-SO2`)

When the unconditional objection short-circuit fires, route the objected run without re-introducing raw log-tail regex fallbacks:
1. Check `staleBlockedReport` first (matching the existing `blocked` path in `Loop.settle`) so an objection from a stale lane base abandons cleanly rather than holding the item.
2. Parse the structured obstacle with `parseObstacle(log)`. If `parseObstacle(log)` is incomplete or has `Kind == ""` (for example, when `stated_ending.cause == "objection"` came from an adapter tool call or partial footer), synthesize a minimal `Obstacle` from `record.StatedEnding.NextActor` and `record.StatedEnding.Evidence` via a pure helper in `internal/statedending` (mapping `tooling`, `trunk`, and `delivery` to their respective `ObstacleKind` values with `EVIDENCE` populated from `stated_ending.evidence`, and mapping `design`, `owner`, `seat`, `access`, or empty/unknown actors to the corresponding `ObstacleKind` or `reportedBlock` payload).
3. For `tooling`, `trunk`, and `delivery` obstacles on regular worker runs (`workerContract`), call `Loop.routeObstacle` first so [working-method matching](../reference/tillr-working-methods.md) (`checkToolingObstacleMethod`, which checks unseen recorded working methods in `.tillr/state.db` before filing a `defect-*` hold), trunk replay/hold, and delivery restage execute identically to a well-formed `RESULT: blocked` footer.
4. For `design`, `owner`, `seat`, `access`, and any obstacle where `Loop.routeObstacle` returns `handled == false`, route through `Loop.reportedBlock` (preserving any pinned branch commit via `abandonFromBase`, never discarding the worker's work) and record node outcome `"blocked"` in `Loop.settleNodeFormat`.

- **Rejected alternative:** Bypassing `Loop.routeObstacle` and sending every `stated_ending.cause == "objection"` run straight to `Loop.reportedBlock`. Rejected because `Loop.reportedBlock` does not perform [working-method matching](../reference/tillr-working-methods.md), trunk-check replay, or delivery restaging, so `OBSTACLE: tooling` and `OBSTACLE: trunk` runs would misroute into `waiting_on: "design"` conflicts instead of using recorded working methods or trunk repair holds.

### 2.3 Keep `Loop` architecture invariants intact (`D-SO3`)

Place all pure stated-ending objection detection and minimal-obstacle synthesis helpers in [`tools/tillr-drain/internal/statedending/ending.go`](../../tools/tillr-drain/internal/statedending/ending.go) (with unit tests in `ending_test.go`), and wire them from existing `tools/tillr-drain/drain/loop.go` and `tools/tillr-drain/drain/workflow.go`. Do not add any new domain `.go` file in `tools/tillr-drain/drain/`, do not add fields or mutexes to `struct Loop`, and do not weaken `TestArchitecture`.

- **Rejected alternative:** Adding a new `objection_settle.go` domain file in `tools/tillr-drain/drain/` or caching objection state on `struct Loop`. Rejected because `TestArchitecture` forbids new domain `.go` files in `drain/` and caps `struct Loop` fields and mutexes; keeping the pure decision logic in `internal/statedending` is both simpler to unit-test and compliant with `TestArchitecture`.

---

## 3. Verification, invariants, and rollout (`D-SO4`)

- **Single cohesive slice (`so1`):** Add the pure helper in [`tools/tillr-drain/internal/statedending/ending.go`](../../tools/tillr-drain/internal/statedending/ending.go), wire the unconditional short-circuit in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) and [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), add unit and settlement regression tests, run `just format` and `just pack-sync`, and commit the synced [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror in the same commit.
- **Rejected alternative (for rollout):** Splitting the `Loop.settle` and `Loop.settleNodeFormat` fixes across separate commits or deferring `just pack-sync`. Rejected because both paths share the same settlement invariant and leaving one unguarded would still allow objected runs to reach `Loop.verify` / `Loop.postGateReview`, while omitting `just pack-sync` breaks the `pack-sync` gate check.
- **Regression coverage:**
  1. **Unit tests (`tools/tillr-drain/internal/statedending/ending_test.go`):** Verify `ObjectionFromRecord` returns `true` for `StatedEnding.Cause == "objection"` (across `tooling`, `trunk`, `delivery`, `design`, `owner`, `seat`, `access`, and incomplete evidence/next-actor combinations) and `false` for `nil`, `"submitted"`, `"missing-output"`, and exception runs.
  2. **Settlement regression tests (`tools/tillr-drain/drain/`):**
     - Reproduce the `seatbench` case: a build run exits `0` with `record.StatedEnding = &run.StatedEnding{Cause: "objection", NextActor: "tooling", Evidence: "..."}` (`RESULT: blocked`, `OBSTACLE: tooling`), including with a commit on the lane branch and/or incomplete footer fields; assert that `Loop.settle` and `Loop.settleNodeFormat` **never** call `Loop.verify` (zero gate invocations) and **never** dispatch `Loop.postGateReview` (`judge-fresh`), and instead route through `Loop.routeObstacle` (preserving [working-method matching](../reference/tillr-working-methods.md) and tooling defect holds).
     - Verify `next_actor` / obstacle routing for `design`, `owner`, `seat`, and `access` falls through to `Loop.reportedBlock` without invoking the gate or `judge-fresh`.
     - Verify a normal `stated_ending.cause == "submitted"` build run with a commit still enters candidate intake, runs the gate, and lands normally.
- **Guard checks:** Run targeted `go -C tools/tillr-drain test`, `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`, and `go run -C tools/tillr ./cmd/pack-sync-check`.
- **Built state (`5c4477ef`, verified at `144b050ed5f0` on 2026-12-16):**
  - `tools/tillr-drain/internal/statedending/ending.go` implements `ObjectionInfo`, `ObjectionFromRecord`, and `ObjectionInfo.MinimalObstacle`; `tools/tillr-drain/internal/statedending/ending_test.go` verifies them in `TestObjectionFromRecordAndMinimalObstacle` (and `TestFromStructuredInput` covers structured ending classification).
  - `tools/tillr-drain/drain/obstacle_route.go` adds `statedObstacle` (preserving report obstacle fields and filling missing kind-required fields from `ObjectionInfo.MinimalObstacle`) and extends `Loop.routeObstacle` and `settleDeliveryObstacle` (with `triage.RouteOutcome.Refused` in `tools/tillr-drain/internal/triage/obstacle_route.go`) so node settlement records `"refused"` vs. `"blocked"` accurately while preserving `checkToolingObstacleMethod`.
  - `Loop.settle` (`tools/tillr-drain/drain/loop.go`) and `Loop.settleNodeFormat` (`tools/tillr-drain/drain/workflow.go`) short-circuit `statedending.ObjectionFromRecord` after attempt-classification guards and before candidate admission, `Loop.verify`, and `Loop.postGateReview`, excluding `BlockConflict != nil` runs and preserving branch commits via `abandonFromBase`.
  - `tools/tillr-drain/drain/preserved_settlement_test.go` adds `TestObjectionSettlementSkipsGateAndPreservesWorkerCommit`, `TestObjectionStatedObstacleKeepsEvidence`, `TestObjectionNodeSettlementSkipsCandidateAdmission`, `TestObjectionNodeStatedToolingAnsweredByRecordedMethod`, `TestObjectionNodeRouteObstacleRecordsTerminalOutcome`, `TestObjectionNodeStaleBaseIsBlockedWithoutConflict`, `TestObjectionNodeFooterlessExplicitCleanWorktree`, and `TestObjectionSubmittedSettlementStillRunsGate`.
  - The [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror shipped in `5c4477ef`. On `144b050ed5f0` (2026-12-16), `go -C tools/tillr-drain test -timeout 60s ./internal/statedending`, `go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(StatedEnding|Objection|RouteObstacle)'`, `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`, and `go run -C tools/tillr ./cmd/pack-sync-check` all passed.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from filed request `TILLR-80` and the existing `tools/tillr-drain` settlement contract on 2026-12-11), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis | Built |
| :--- | :--- | :--- | :--- | :--- | :--- |
| <a id="D-SO1"></a>`D-SO1` | **Treat `record.StatedEnding.Cause == "objection"` as an unconditional short-circuit before candidate intake, the verification gate, and `judge-fresh`.** Inspect `record.StatedEnding` via a pure helper in `internal/statedending` in both `Loop.settle` and `Loop.settleNodeFormat` so an objected writer run never falls through to `Loop.verify` or `Loop.postGateReview`, even with a branch commit or incomplete footer fields. | Keeping candidate intake as the default when `workerEndingProblem(log)` is non-empty or a branch commit exists and letting `judge-fresh` detect the objection. | Designer (from filed request `TILLR-80`), 2026-12-11 | Directly closes the `seatbench` fall-through where an objected build run burned 12.5s of gate and 333s / 2.34M tokens of `judge-fresh`, matching [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md)'s stated-ending contract. | Yes (`5c4477ef`, `so1`) |
| <a id="D-SO2"></a>`D-SO2` | **Route objected writer runs directly per `next_actor` and obstacle kind, preserving loop-level `Loop.routeObstacle` for `tooling`, `trunk`, and `delivery` and using `Loop.reportedBlock` for `design`, `owner`, `seat`, `access`, and fallbacks.** Synthesize a minimal `Obstacle` from `stated_ending.evidence` when `parseObstacle(log)` is incomplete so loop-level routing executes cleanly. | Bypassing `Loop.routeObstacle` and sending every `stated_ending.cause == "objection"` run directly to `Loop.reportedBlock`. | Designer (from filed request `TILLR-80`), 2026-12-11 | Preserves [working-method matching](../reference/tillr-working-methods.md) (checking unseen recorded working methods in `.tillr/state.db` before filing a `defect-*` hold) and tooling/trunk/delivery obstacle routing without re-introducing raw log-tail fallbacks or losing pinned branch commits. | Yes (`5c4477ef`, `so1`) |
| <a id="D-SO3"></a>`D-SO3` | **Place pure objection detection and minimal-obstacle synthesis helpers in existing `tools/tillr-drain/internal/statedending/ending.go` and wire them from existing `loop.go` and `workflow.go`.** Add zero new domain `.go` files in `tools/tillr-drain/drain/` and zero fields or mutexes to `struct Loop`. | Adding a new domain `.go` file under `tools/tillr-drain/drain/` or storing objection state on `struct Loop`. | Designer (from filed request `TILLR-80`), 2026-12-11 | Respects `TestArchitecture` package and `struct Loop` ceilings while keeping the pure classification logic directly unit-testable in `internal/statedending`. | Yes (`5c4477ef`, `so1`) |
| <a id="D-SO4"></a>`D-SO4` | **Deliver as one trunk-green slice (`so1`) updating `internal/statedending/ending.go`, `drain/loop.go`, `drain/workflow.go`, and regression tests, and syncing `yolo-packs/tillr/` with `just pack-sync` in the same commit.** | Splitting `Loop.settle` and `Loop.settleNodeFormat` across separate commits or deferring the `yolo-packs/tillr/` mirror sync. | Designer (from filed request `TILLR-80`), 2026-12-11 | Keeps both settlement entry points, regression tests, and the pack mirror atomic so no intermediate commit leaves a fall-through path or fails `pack-sync`. | Yes (`5c4477ef`, `so1`) |
