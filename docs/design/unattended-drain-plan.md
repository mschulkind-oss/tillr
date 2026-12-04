---
title: "Eight rules that let the drain run unattended — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-04
planning-actions: none
depends-on:
  - unattended-drain.md
summary: "Ground truth on HEAD and 10 build tasks (t1–t10) closing the remaining gaps across Rules 1–8 of docs/design/unattended-drain.md; all four owner questions (OQ-UD1–OQ-UD4) are ruled, so all tasks dispatch without question holds."
vantage:
  status-chip: true
---

# Eight rules that let the drain run unattended — implementation plan

**Design:** [`unattended-drain.md`](./unattended-drain.md)

All four owner questions ([`OQ-UD1`](./unattended-drain.md#OQ-UD1) through [`OQ-UD4`](./unattended-drain.md#OQ-UD4)) were ruled on 2026-11-21 in [`docs/design/unattended-drain.md`](./unattended-drain.md), so no task waits on open questions. The task cuts, package placements, and verification steps below are the designer's engineering choices, which the owner may overturn.

## Ground truth on HEAD

- **Already built — Rule 7 rewritten blocker landings (`D-UD11`):** `drain.trunk-rewrite-absorbed`, `tillr drain accept-rewrite` ([`tools/tillr-drain/fixer/trunk_rewrite_accept.go`](../../tools/tillr-drain/fixer/trunk_rewrite_accept.go)), and the hold rule in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) are landed on `HEAD`.
- **Already built — Rule 2 automatic revert onto a moved trunk (`D-UD1` partial) and fixer filing:** [`tools/tillr-drain/drain/gate_replay_revert_test.go`](../../tools/tillr-drain/drain/gate_replay_revert_test.go), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), and [`tools/tillr-drain/drain/heavy_link.go`](../../tools/tillr-drain/drain/heavy_link.go) implement moved-trunk revert replay and fixer filing; recording the failing gate tier on every first-red landing and guaranteeing repair for every finished red verdict regardless of subsequent landings remain to be completed (`t1`).
- **Already built — Rule 3 `tier: live` checks and upstream drift filing (`D-FG3`):** [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) and [`tools/tillr-drain/remotesync/fork_drift.go`](../../tools/tillr-drain/remotesync/fork_drift.go) handle `tier: live` and upstream drift filing; explicit `outside_inputs` check declarations and fork-gate patch-diff package scoping remain (`t5`).
- **Already built — Rule 4 per-item worktrees and disk accounting (partial):** `<lane-root>/<item-id>/worktree`, [`tools/tillr-drain/internal/worktreebudget/`](../../tools/tillr-drain/internal/worktreebudget/), and [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go) provide per-item worktrees and disk budget plumbing, while `--lanes` / `--max-agents` still bounds lanes rather than running workers only (`t9`).
- **Already built — Rule 6 hermetic scenario harness and binary roll plumbing (partial):** [`tools/tillr/scenario/`](../../tools/tillr/scenario/) and [`tools/tillr-roll/roll/`](../../tools/tillr-roll/roll/) provide scenario harness and roll plumbing; the full Section 7 incident-class scenario suite (`t6`) and scenario-admitted binary rolling without holding worker starts (`t7`) remain.
- **Already built — Rule 7 hold-rules table and operator-decision elimination (partial):** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) (`TestEveryReasonConstantHasAHoldRule`) and [`docs/design/operator-decisions-inside-tillr-plan.md`](./operator-decisions-inside-tillr-plan.md) cover core hold rules; reserved-decision metadata validation, remaining fence retirement, report-only verifier refusal amendment, and `replaces` blocker tracking remain (`t3`).
- **Already built — Rule 8 core `tillr-watch` rules (partial):** [`tools/tillr-watch/rules/drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml), [`drain-operator-hold.toml`](../../tools/tillr-watch/rules/drain-operator-hold.toml), [`drain-obstacle-hold.toml`](../../tools/tillr-watch/rules/drain-obstacle-hold.toml), [`drain-loop-fault.toml`](../../tools/tillr-watch/rules/drain-loop-fault.toml), [`drain-loop-no-pass.toml`](../../tools/tillr-watch/rules/drain-loop-no-pass.toml), [`drain-repeated-refusal.toml`](../../tools/tillr-watch/rules/drain-repeated-refusal.toml), and [`trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml) are present; adding the `trunk-red-no-repair` watch rule and verifying the observable Section 6.8 rules remains in `t8`, while emitting the missing producer events/fields (repaired check ID on repair refusals, free-worker-slot-with-ready-work state after `t9`, and `incident_class` on item filing) and adding their three watch rules is tracked in `t10`.

## Map and traps

- **Drain architecture ceiling (`TestArchitecture`):** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Place new domain code under `tools/tillr-drain/internal/` (no new domain `.go` file directly in `tools/tillr-drain/drain/`), keep `*_bridge.go` and `*_aliases.go` files restricted to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.
- **Pack mirror and formatting:** Every task touching `tools/tillr*` must stage new files first, run `just format`, and run `just pack-sync` in the same commit so the pack mirror stays identical.
- **Scenario determinism (`D-UD5`, `D-UD6`):** Scenarios under `tools/tillr/scenario/` must not sleep, read the wall clock, or depend on machine load.

## Tasks

### Task t1: Record gate tier on first-red landings and guarantee repair for every finished red verdict

Complete Rule 2 (`D-UD1`) across [`tools/tillr-drain/heavy/status.go`](../../tools/tillr-drain/heavy/status.go) and [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) so every first-red landing records which gate tier held the failing check and every finished red verdict produces a revert or fixer even when a later landing arrives before the verdict is processed.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain ./heavy -run 'FirstRed|Revert|HeavyLoop'`
- **Criteria:**
  - **c1:** Every first-red landing recorded by [`tools/tillr-drain/heavy/status.go`](../../tools/tillr-drain/heavy/status.go) and [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) records which gate tier held the failing check.
  - **c2:** Targeted tests verify that a finished red verdict still produces a revert or fixer (and logs either the filed fixer item or the reason no item was created) even when a later landing arrives before the verdict is processed.

### Task t2: Enforce per-item fault isolation with effectful-step fault injection

Enforce Rule 5 (`D-UD4`) across [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) by enumerating every effectful pass step (stage, pin, preserve, record, start a gate, land, clean up), testing fault injection at each step, and guarding against unenumerated effectful steps.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'FaultInjection|EffectfulStep'`
- **Criteria:**
  - **c1:** Every effectful pass step in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) (stage, pin, preserve, record, start a gate, land, clean up) is enumerated in a step table, and a guard test fails if a new effectful step is added without a corresponding fault-injection row.
  - **c2:** Fault-injection tests at each enumerated step assert that failure keeps the loop running, holds only that item with the named cause, sets no flag read by another item's start, and starts a second ready item in the same pass.

### Task t3: Enforce reserved-decision hold-table checks, fence retirement, report-only refusal amendment, and refiled-blocker tracking

Complete Rule 7 ([`OQ-UD4`](./unattended-drain.md#OQ-UD4), `D-UD7`, `D-UD9`) across [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) so operator holds declare reserved decisions, remaining active fence enforcement is retired in favor of the deny-list, report-only verifier refusals amend without rebuilding, and waiters follow closed-and-refiled blockers.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./holdrules ./drain -run 'HoldRule|ReservedDecision|Fence|ReportOnly|Replaces'`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) requires every hold reason whose mover is `operator` to declare which decision it reserves, and a unit test fails if any operator-moved reason omits it (`D-UD7`).
  - **c2:** Any remaining active fence enforcement is retired in favor of the shared-state deny-list ([`OQ-UD4`](./unattended-drain.md#OQ-UD4)), report-only verifier refusals amend the report against the same candidate without rebuilding (`D-UD9`), and `replaces` links allow waiters to follow a closed-and-refiled blocker automatically.

### Task t4: Run module suites in the lane gate for `tools/tillr*` and `tools/gate/` changes

Implement Rule 1 ([`OQ-UD1`](./unattended-drain.md#OQ-UD1)) across [`tools/tillr-gate/`](../../tools/tillr-gate/) and [`tools/gate/checks/`](../../tools/gate/checks/) so a candidate modifying a Go module under `tools/tillr*` includes that module's whole suite in its pre-merge lane gate plan (and `tools/gate/` changes include gate self-tests), while changes outside those paths keep the short gate.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test -timeout 60s . ./goaffected -run 'ModuleSuite|GatePlan|TestClassificationScanGoSites|TestEdgesFileHonestAndEnvRead'`
- **Criteria:**
  - **c1:** A candidate changing any file inside a Go module under `tools/tillr*` includes that module's whole suite in its lane gate plan, and a candidate changing `tools/gate/` includes the gate's self-tests.
  - **c2:** Changes outside `tools/tillr*` and `tools/gate/` keep the short lane gate without adding module suites.

### Task t5: Declare outside inputs on gate checks and scope fork gates to patched packages

Implement Rule 3 (`D-UD2`, `D-UD3`) across [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) and [`tools/tillr-gate/`](../../tools/tillr-gate/) so checks declare outside inputs and report/file work instead of refusing candidates, and fork/rebase gates test only packages differing between upstream base and fork head without live credentials.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test -timeout 60s . -run 'OutsideInput|ForkGate|CheckFile|TestClassificationScanGoSites'`
- **Criteria:**
  - **c1:** [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) supports `outside_inputs` declarations on checks, and checks with outside inputs report or file work rather than appearing as the failing check of a candidate refusal (`D-UD2`).
  - **c2:** Fork and rebase gate planning scopes package selection to packages differing between the upstream base and the fork head and runs without live credentials (`D-UD3`).

### Task t6: Build the deterministic incident-class scenario suite

Implement Rule 6's scenario suite (`D-UD6`) under [`tools/tillr/scenario/`](../../tools/tillr/scenario/) covering every incident class in Section 7 of [`docs/design/unattended-drain.md`](./unattended-drain.md) against a throwaway repository and store.

- **Seat:** `build`
- **After:** t1, t2, t3, t4, t5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 120s ./scenario -run 'TestScenario'`
- **Criteria:**
  - **c1:** [`tools/tillr/scenario/`](../../tools/tillr/scenario/) contains a deterministic scenario for every incident class row in Section 7 of [`docs/design/unattended-drain.md`](./unattended-drain.md) that requires a scenario or check.
  - **c2:** Every scenario runs against a throwaway repository and store with no sleeps, wall-clock reads, or machine-load dependence.

### Task t7: Gate binary rolls on the scenario suite without holding worker starts

Implement Rule 6's roll admission (`D-UD5`) across [`tools/tillr-roll/roll/`](../../tools/tillr-roll/roll/), [`tools/tillr-drain/restart/`](../../tools/tillr-drain/restart/), and [`tools/tillr-drain/drain/build.go`](../../tools/tillr-drain/drain/build.go) so new drain builds run the scenario suite while the live loop keeps running the old binary and starting workers, swapping between passes on green and filing a trunk failure on red.

- **Seat:** `build`
- **After:** t6
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-roll test -timeout 60s ./roll && go -C tools/tillr-drain test -timeout 60s ./restart ./drain -run 'Roll|Build'`
- **Criteria:**
  - **c1:** A new drain build runs the scenario suite in [`tools/tillr-roll/roll/`](../../tools/tillr-roll/roll/) and [`tools/tillr-drain/restart/`](../../tools/tillr-drain/restart/) while the live loop continues running the old binary and starting workers without holding starts for pending rolls or in-flight gates.
  - **c2:** On green, the loop swaps to the new binary between passes and records the admitting scenario run on the loop's build line ([`tools/tillr-drain/drain/build.go`](../../tools/tillr-drain/drain/build.go)); on red, the loop stays on the old binary and files a trunk failure for Rule 2 repair.

### Task t8: Complete the Rule 8 `tillr-watch` alert rules and defaults

Complete the watch-only portion of Rule 8 (`D-UD10`, designer's split, which the owner may overturn) in [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/) covering every Section 6.8 row observable from events already in the store. The three Section 6.8 rows that require new producer fields or events (`Repair refused` per repaired check, `Slot idle with work ready`, and `Same class twice`) are split into `t10`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-watch test -timeout 60s . -run 'TrunkRedNoRepair|OperatorHold|ObstacleHold|LoopFault|BackendClosed|TriageCutover'`
- **Criteria:**
  - **c1:** [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/) includes a `trunk-red-no-repair` rule (`pattern = "duration_without_event"`, `group_by = "global"`, `threshold_duration = "10m"`, `window` longer than `10m`) that fires when a red `drain.heavy-progress` (`phase == "ended"` and `outcome == "red"`) goes `10m` without a `drain.revert`, an `item.add` matching `^fixer-main-`, or a green `drain.heavy-progress` (`phase == "ended"` and `outcome == "green"`), with its delivery classified in [`tools/tillr-watch/triage_cutover_test.go`](../../tools/tillr-watch/triage_cutover_test.go), while keeping the existing immediate Section 6.8 rules intact (`drain-operator-hold.toml`, `drain-obstacle-hold.toml`, `drain-loop-fault.toml`, `drain-backend-closed.toml`; do not delay `drain-operator-hold.toml` or `drain-obstacle-hold.toml` to `15m`).
  - **c2:** Targeted tests in [`tools/tillr-watch/`](../../tools/tillr-watch/) verify that `trunk-red-no-repair` fires after `10m`, does not fire or clears when `drain.revert`, `fixer-main-*` `item.add`, or green `drain.heavy-progress` arrives within `10m`, and executes no autonomous remedies, while existing tests for `drain-operator-hold`, `drain-obstacle-hold`, `drain-loop-fault`, `drain-backend-closed`, and `triage_cutover_test.go` continue to pass.

### Task t9: Bound worktrees by disk check rather than a count multiplier

Implement Rule 4 ([`OQ-UD2`](./unattended-drain.md#OQ-UD2)) across [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), [`tools/tillr-drain/internal/worktreebudget/`](../../tools/tillr-drain/internal/worktreebudget/), and [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go) so `--lanes` / `--max-agents` bounds running workers only, idle worktrees do not consume worker slots, and worktrees are refused only when the disk budget check fails.

- **Seat:** `build`
- **After:** t2, t3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./internal/worktreebudget ./drain -run 'WorktreeBudget|WorkerSlot|Why'`
- **Criteria:**
  - **c1:** `--lanes` / `--max-agents` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) limits running workers only; held, blocked, or gate-waiting items keep their worktree in [`tools/tillr-drain/internal/worktreebudget/`](../../tools/tillr-drain/internal/worktreebudget/) without counting against worker slots so ready items start whenever a worker slot is free.
  - **c2:** New worktrees are refused only when the disk check fails (naming the disk check), worktrees are removed when their item lands, closes, or is preserved to a ref, and [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go) reports the active worktree count.

### Task t10: Emit missing Rule 8 producer events and add the remaining `tillr-watch` alert rules

Complete the remaining three Section 6.8 alert rules (`D-UD10`, designer's split, which the owner may overturn) by adding their producer events/fields in [`tools/tillr-drain/`](../../tools/tillr-drain/) and [`tools/tillr-item/`](../../tools/tillr-item/) and the corresponding rules and tests in [`tools/tillr-watch/`](../../tools/tillr-watch/).

- **Seat:** `build`
- **After:** t8, t9
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain ./internal/storelog -run 'RepairRefusal|SlotIdle' && go -C tools/tillr-item test -timeout 60s . -run 'IncidentClass' && go -C tools/tillr-watch test -timeout 60s . -run 'RepairRefused|SlotIdle|SameClass|TriageCutover'`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/`](../../tools/tillr-drain/) records the repaired check ID on fixer and revert refusals (without altering `drain-repeated-refusal.toml`'s cross-item cause grouping), emits slot-idle-with-ready-work state/transition events when a worker slot is free while a ready item waits (using `t9`'s worker-slot accounting), and [`tools/tillr-item/`](../../tools/tillr-item/) records `incident_class` on `item.add` events when supplied.
  - **c2:** [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/) adds rules and targeted tests for the three producer-backed Section 6.8 rows — repair refused twice for the same check (`2` refusals), free worker slot idle with ready work (`2m`), and same incident class twice in one run (`2` incidents) — with their delivery classified in [`tools/tillr-watch/triage_cutover_test.go`](../../tools/tillr-watch/triage_cutover_test.go) and without executing autonomous remedies.
