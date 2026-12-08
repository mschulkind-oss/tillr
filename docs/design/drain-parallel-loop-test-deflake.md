---
title: "Deflake drain loop tests that fail under heavy parallel load"
status: accepted
stage: DECIDED
stage-since: 2026-12-08
updated: 2026-12-08
tags:
  - tillr
  - drain
  - testing
  - parallelism
  - reliability
  - design
summary: "Specifies diagnosis, root-cause elimination, and parallel -race verification for five tools/tillr-drain/drain loop tests that fail intermittently with rejected/held candidates or double-counted runs under heavy parallel load while passing under -parallel 1."
depends-on:
  - drain-subpackages-and-parallel-tests.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Deflake drain loop tests that fail under heavy parallel load

**Status:** 2026-12-08. Decided; implementation has not started. [`D-DPL1`](#D-DPL1) through [`D-DPL4`](#D-DPL4) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed request and standing parallel-test rulings in [`drain-subpackages-and-parallel-tests.md`](./drain-subpackages-and-parallel-tests.md)), not owner rulings; the owner may overturn any of them. The single implementation task `dpl1` lives in [`drain-parallel-loop-test-deflake-plan.md`](./drain-parallel-loop-test-deflake-plan.md).

> **In short.** Five `t.Parallel()` drain loop tests pass sequentially (`-parallel 1`) but fail intermittently under `-race` at heavy host load with rejected or held candidates and double-counted runs. This design locks the investigation and fix contract: reproduce under targeted parallel `-race` load, remove the underlying timing dependence in the drain loop or test harness without dropping `t.Parallel()` or adding sleep-based masking, and pin the fix with regression coverage.

**Why it matters.** Under [`drain-subpackages-and-parallel-tests.md`](./drain-subpackages-and-parallel-tests.md), `tools/tillr-drain/drain` runs hermetic tests natively in parallel to keep `go-test-tillr-drain` under the pre-gate budget. Intermittent parallel-only flakes under `-race` turn valid landing candidates red, waste drain retries, and violate the standing rule that every flake is a defect ([`operating-rulings.md`](../reference/operating-rulings.md)).

**The shape.** Keep all five tests parallel (`t.Parallel()`) and preserve every semantic assertion. Trace and eliminate the timing dependence across the shared `newLoopFixture` / `Loop.Run` execution path (wall-clock contention windows, `/proc` surviving-process teardown races, SQLite busy retries, run settlement / spend accounting idempotency, and test-harness synchronization), then verify with repeated targeted parallel `-race` runs and `TestArchitecture`.

**Cost.** Zero new binaries, zero store schema changes, zero new domain `.go` files in `tools/tillr-drain/drain/`, and zero weakening of `t.Parallel()`, `-race`, or `TestArchitecture` ceilings.

**Start at [Section 2](#2-fix-contract-and-constraints)** — the exact constraints, candidate timing surfaces, and verification rules.

**Needs your ruling:** None. Treating flakes as defects, preserving native `t.Parallel()` isolation ([`OQ-DPT2`](./drain-subpackages-and-parallel-tests.md#OQ-DPT2)), and preserving `TestArchitecture` ceilings are settled standing rulings under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-DPL1`](#D-DPL1)–[`D-DPL4`](#D-DPL4) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./drain-parallel-loop-test-deflake-plan.md) (`dpl1` implementation slice), [Sub-package boundaries and native `t.Parallel()` test isolation for `tools/tillr-drain/drain`](./drain-subpackages-and-parallel-tests.md) (parallel test contract and [`OQ-DPT2`](./drain-subpackages-and-parallel-tests.md#OQ-DPT2)), and [Standing operating rulings](../reference/operating-rulings.md).

---

## 1. Affected tests and observed failure modes

Verified on `571eea12bc08` on 2026-12-08. All five tests live in `tools/tillr-drain/drain/`, call `t.Parallel()`, construct an isolated fixture via `newLoopFixture` and `f.steps(...)` (driving the real `tillr-run` and `tillr-item` sibling binaries with a frozen `Now` clock and shell stub scripts), and execute `loop.Run(context.Background())`:

| Test | File | Key assertions sensitive to timing flakes |
| :--- | :--- | :--- |
| `TestTheLoopMeasuresWhatEveryRunSpentAndRunsOn` | [`tools/tillr-drain/drain/loop_test.go`](../../tools/tillr-drain/drain/loop_test.go) | `result.Stop == StopQueueDrained`, `result.Landed == 2`, `assertCoordinatorGenerations(t, result, 4)`, `result.Tokens == 2_000_000`, `result.SpendUSD == 6` |
| `TestALandedDrainIsNotARepeatedRefusal` | [`tools/tillr-drain/drain/loop_test.go`](../../tools/tillr-drain/drain/loop_test.go) | `result.Landed == 2`, `result.Rejected == 0`, `result.RepeatedRefusal == nil` |
| `TestAFailedCandidateGoesBackToItsWorkerUntilItRepeats` | [`tools/tillr-drain/drain/loop_test.go`](../../tools/tillr-drain/drain/loop_test.go) | `result.Rejected == 2`, `result.Landed == 0`, `adapter` count `== 2`, `returnedThenRepeated` |
| `TestConflictWithToolsAndMirrorHandsOnlyToolsPathToWorkerAndRegeneratesMirror` | [`tools/tillr-drain/drain/conflict_mirror_test.go`](../../tools/tillr-drain/drain/conflict_mirror_test.go) | `result.Landed == 1`, `len(stage.specs) == 2`, returned conflict detail excludes mirror path, landed mirror regenerated |
| `TestItemWorktreesRepairStagingFailureSurvivesRestartWithoutCancelingSiblings` | [`tools/tillr-drain/drain/item_worktrees_restart_ext_test.go`](../../tools/tillr-drain/drain/item_worktrees_restart_ext_test.go) | Siblings `item_042` and `item_043` land (`result.Landed == 2`), `stage.calls >= 1`, restart preserves `stage-failed` hold, corrected restart lands `item_041` |

**Reported failure signatures under `-race` with heavy parallel load (host load average > 160; passing alone under `-parallel 1`):**

1. **Unexpectedly rejected or held candidates:** a candidate that should land (or repeat cleanly once) is refused or held under CPU/IO contention, inflating `result.Rejected`, lowering `result.Landed`, or stopping with a held item.
2. **A run counted twice:** spend or invocation accounting observes an extra run or duplicate settlement (e.g., `result.Tokens` / `result.SpendUSD` exceeding the two expected runs in `TestTheLoopMeasuresWhatEveryRunSpentAndRunsOn`, or extra staged specs / adapter invocations).

---

## 2. Fix contract and constraints

### 2.1 Candidate timing surfaces to inspect during reproduction (`D-DPL2`)

Because all five tests share `newLoopFixture`, `ProcessSteps`, and `Loop.Run`, the build step must reproduce under targeted parallel `-race` execution (never whole-module `go test ./...`) and inspect these concrete surfaces before changing code:

1. **Wall-clock contention windows under heavy load:** `runClaimWindow` (`2 * time.Second` in [`tools/tillr-drain/drain/claim_gate.go`](../../tools/tillr-drain/drain/claim_gate.go)) and SQLite `SQLITE_BUSY` contention between concurrent `Loop` writers and `tillr-run`/`tillr-item` subprocesses.
2. **Surviving-process `/proc` teardown race:** `checkSurvivingRunProcesses` ([`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go) and `SurvivingRunProcessesWithOptions` in [`tools/tillr-drain/internal/procguard/surviving_processes.go`](../../tools/tillr-drain/internal/procguard/surviving_processes.go)) scanning `/proc` immediately after `tillr-run` exits while short-lived child shell/`git`/`extract-report` processes are still tearing down under high CPU load, which holds the item as `run-processes-live`.
3. **Run settlement and spend accounting idempotency:** `Loop.countSpend`, `Loop.runAlreadySettled`, and `Loop.settle` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)) plus any re-dispatch path that can launch or settle a second run for an item whose first run experienced a transient timing failure.
4. **Test-harness synchronization:** `recordingStager.Stage` ([`tools/tillr-drain/drain/conflict_test.go`](../../tools/tillr-drain/drain/conflict_test.go), unsynchronized `specs` slice) and `failingItemWorktreeRepairStager` ([`tools/tillr-drain/drain/item_worktrees_restart_ext_test.go`](../../tools/tillr-drain/drain/item_worktrees_restart_ext_test.go), file-polling handshake and unsynchronized `calls` field).

### 2.2 Non-negotiable constraints (`D-DPL1`, `D-DPL3`, `D-DPL4`)

- **Keep `t.Parallel()` intact (`D-DPL1`).** Do not remove `t.Parallel()` from any of the five tests, do not force `-parallel 1`, and do not weaken or delete assertions on `Landed`, `Rejected`, `Tokens`, `SpendUSD`, `RepeatedRefusal`, `stage.specs`, or lane IDs.
- **Remove the timing dependence rather than masking it (`D-DPL2`).** Do not paper over the flake with arbitrary `time.Sleep` padding or silent test-level retries. Fix the race, synchronization gap, or transient-contention handling directly where it occurs (production code in `tools/tillr-drain` or `tools/tillr-run`, and/or test-harness synchronization in `tools/tillr-drain/drain/*_test.go`).
- **Respect `TestArchitecture` and pack sync (`D-DPL3`).** Do not add new domain `.go` files to `tools/tillr-drain/drain/` (place new production helpers in an existing `internal/<pkg>` if needed) and never raise or weaken any ceiling in `TestArchitecture`. Run `just format` (after `git add`) and `just pack-sync` so [`yolo-packs/tillr`](../../yolo-packs/tillr/) matches `tools/tillr*` in the same commit.
- **Pin the fix with targeted regression coverage (`D-DPL4`).** Include a focused regression test covering the exact timing dependence removed, and verify all five named tests pass repeatedly in parallel under `-race`.

---

## 3. Invariants and verification

- **Invariants:**
  - All five named tests keep `t.Parallel()` and pass under `-race` with `-parallel 5` and repeated `-count` runs alongside sibling contention.
  - `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes with zero ceiling changes.
  - `just fast-checks` and `tools/gate/repo-gate pack-sync` pass on the final commit.
- **Targeted verification (never whole-module `go test ./...`):**
  - Run only the targeted `-run` pattern covering the five named tests (and any new regression test) with `-race -parallel 5 -count=3 -timeout 180s`, plus `TestArchitecture` and the repository guard tests required for Go changes.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request and [`drain-subpackages-and-parallel-tests.md`](./drain-subpackages-and-parallel-tests.md) on 2026-12-08), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-DPL1"></a>`D-DPL1` | **Preserve `t.Parallel()` and all semantic assertions on all five tests.** Do not serialize the tests or weaken their checks to make them pass. | Designer (from filed request), 2026-12-08 | Removing `t.Parallel()` would regress the native parallel-test contract settled in [`drain-subpackages-and-parallel-tests.md`](./drain-subpackages-and-parallel-tests.md) ([`OQ-DPT2`](./drain-subpackages-and-parallel-tests.md#OQ-DPT2)). |
| <a id="D-DPL2"></a>`D-DPL2` | **Eliminate the root timing dependence directly rather than masking it with sleeps or retries.** Reproduce under targeted parallel `-race` load, fix the underlying production or harness race/contention bug causing rejected/held candidates or double-counted runs, and reject sleep-based workarounds. | Designer (from filed request), 2026-12-08 | Standing rule: a flake is a defect; sleep padding only shifts the failure threshold under higher load. |
| <a id="D-DPL3"></a>`D-DPL3` | **Preserve `TestArchitecture` ceilings and commit `just format` + `just pack-sync` in the same commit.** Any new production helper goes in an appropriate `internal/*` package, never as a new domain file in `drain/`. | Designer (from standing rules), 2026-12-08 | Enforced by the landing gate's `drain-architecture`, `format`, and `pack-sync` checks. |
| <a id="D-DPL4"></a>`D-DPL4` | **Add targeted regression coverage for the removed timing dependence and verify with repeated parallel `-race` runs.** Pin the exact race or contention path in a unit/targeted test and run all five tests together under `-race -parallel 5 -count=3`. | Designer (from standing rules), 2026-12-08 | Repository rule: every fixed defect carries a regression test in the same commit so the timing dependence cannot return silently. |
