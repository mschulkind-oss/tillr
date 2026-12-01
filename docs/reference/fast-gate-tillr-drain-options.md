---
title: "Fast-gate pre-merge selection for tillr-drain"
status: accepted
stage: CURRENT
verified: 2026-12-01
verified_commit: 9b9adc3642447d6a50458f89e9843a5b1d3a8c21
covers:
  - tools/tillr-gate/goaffected/select.go
  - tools/gate/checks/go-test-tillr-drain.json
  - tools/gate/checks/go-build.json
  - tools/tillr-watch/rules/fast-gate-slow.toml
  - tools/tillr-drain/internal/gatespans/gate_timing.go
tags: [tillr, gate, drain, watch, testing, reference]
summary: "How pre-merge go-affected defers github.com/mschulkind-oss/tillr-drain/drain to after-merge proof while keeping go-build, leaf subpackages, and consumer tests before the merge, and keeping fast-gate-median-slow at 90 s."
vantage:
  status-chip: true
---

# Fast-gate pre-merge selection for tillr-drain

**Status:** Verified 2026-12-01 against `9b9adc3642447d6a50458f89e9843a5b1d3a8c21`.

When a change touches `tools/tillr-drain/drain`, the pre-merge `go-affected` check omits `github.com/mschulkind-oss/tillr-drain/drain` from pre-merge test execution and proves it after the merge in `go-test-tillr-drain`. Pre-merge checks still compile every production and test file in `tools/tillr-drain` via `go-build` and run all non-deferred `tools/tillr-drain` subpackages and affected consumer packages before the merge.

| Component | Lives in |
| :--- | :--- |
| Pre-merge deferred package set | [`tools/tillr-gate/goaffected`](../../tools/tillr-gate/goaffected/select.go) (`DeferredProofPackages`, `SelectAffectedPackagesWithDrop`) |
| Whole-tree Go compilation | [`tools/gate/go_build.go`](../../tools/gate/go_build.go) (`go-build` check) |
| After-merge `tillr-drain` proof | [`tools/gate/checks/go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json), [`tools/tillr-drain/heavyrun`](../../tools/tillr-drain/heavyrun/heavy.go) (`HeavyRunner`) |
| Fast-gate median timing and alert rules | [`tools/tillr-drain/internal/gatespans`](../../tools/tillr-drain/internal/gatespans/gate_timing.go) (`MedianFastGateTiming`), [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml) |
| Trunk-proof failure recovery | [`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/fixer_gate.go) (`settleFixerGate`, `openFixerFor`, `revertFromGateReplay`) |

**Reads with:** [the gate reference](./gate.md), [drain suite trunk recovery](./drain-suite-trunk-recovery.md), [landing principles](../design/landing-principles.md), and [authority, not approval](./authority-not-approval.md).

---

## 1. Principles and invariants

The `github.com/mschulkind-oss/tillr-drain/drain` package holds roughly two thousand subprocess-heavy integration tests that exercise live drain loops, Git worktrees, and SQLite transactions. Running that suite before the merge cannot clear the `90 s` median fast-gate alert threshold even without contention, discards passed gates whenever concurrent landings advance `main` into a squash conflict, and drives host CPU contention that slows unrelated lanes.

Four invariants govern the split between pre-merge checks and after-merge proof:

1. **Gate code never lands on deferred proof.** Suites under `tools/tillr-gate/` and `tools/gate/` always run before the merge ([`OQ-GR3`](./gate.md#OQ-GR3), [`D-GR50`](./gate.md#D-GR50), [`I3`](./gate.md#I3)).
2. **Non-test edits still trigger consumer and subpackage tests.** Editing production files under `tools/tillr-drain/drain` records `github.com/mschulkind-oss/tillr-drain/drain` in `changedPkgs`, so reverse test importers, `builds`/`reads` edge consumers, and non-deferred leaf subpackages still run before the merge.
3. **Every file still compiles before the merge.** `go-build` (`go test -exec true ./...`) compiles all production and test files across `tools/tillr-drain/...`, catching syntax, type, and test-build breaks before landing.
4. **Heavy proof inputs cover every transitive dependency.** [`tools/gate/checks/go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json) declares `reads` covering `tools/tillr-drain/`, sibling `builds` modules, transitive dependencies, and shared gate and configuration files so result memory ([`D-GR8`](./gate.md#D-GR8)) never reuses a stale pass.

---

## 2. How pre-merge selection and deferred proof work

### Pre-merge selection (`DeferredProofPackages`)

`SelectAffectedPackagesWithDrop` in [`tools/tillr-gate/goaffected`](../../tools/tillr-gate/goaffected/select.go) defaults its `dropPackages` filter to `DeferredProofPackages`, which currently lists `github.com/mschulkind-oss/tillr-drain/drain` and `github.com/mschulkind-oss/tillr/scenario`. When selecting packages for a diff:

- `DeferredProofPackages` entries are excluded from `allReads`, avoiding unnecessary graph loads when a change touches only paths read exclusively by a deferred package.
- Deferred packages are omitted from `selected` across all four selection reasons (`changed`, `import`, `edge`, and `floor`).
- Non-test `.go` edits under `tools/tillr-drain/drain/` still add `github.com/mschulkind-oss/tillr-drain/drain` to `changedPkgs`, so reverse test importers and declared `builds`/`reads` consumers still run before the merge.
- All other `tools/tillr-drain` subpackages (such as `heavyrun`, `forkgate`, and `internal/*`) remain in pre-merge `go-affected`.

### After-merge proof and failure recovery

Under `landing_strategy: after-merge` in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json), `HeavyRunner` in [`tools/tillr-drain/heavyrun`](../../tools/tillr-drain/heavyrun/heavy.go) runs `tillr-gate checks --heavy-tree` against the coalesced trunk tip:

- **Deployment protection:** `refs/tillr/green` advances only when the full after-merge proof passes ([`D-GR5`](./gate.md#D-GR5)). Broken `tillr-drain` code that passes `go-build` and consumer tests never replaces the running `tillr-drain loop` binary.
- **Tip judgment and fixer filing:** `HeavyRunner.judgeTip` evaluates the trunk tip directly. When `go-test-tillr-drain` fails, the drain links an existing open fixer via `openFixerFor` or files a `fixer-main-<sha>` item whose pre-merge `settleFixerGate` ([`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/fixer_gate.go)) runs `go-test-tillr-drain` before landing.
- **Attribution and revert:** When `auto_revert` is enabled and culprit attribution (`SearchFirstRed` / `revertFromGateReplay` in [`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/trunk.go)) isolates a single offending landing on a clean tip, the drain reverts the landing and returns the failure to the originating lane.

### Fast-gate timing and slow-gate alerts

`MedianFastGateTiming` in [`tools/tillr-drain/internal/gatespans`](../../tools/tillr-drain/internal/gatespans/gate_timing.go) computes the median `wall_ms` over the last 20 `drain.fast-gate-timing` events (`window[9] + (window[10]-window[9])/2` once 20 events exist). [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml) opens `fast-gate-median-slow` when `median20_wall_ms` exceeds `90 s` over a 24-hour window and `fast-gate-run-slow` when a single run's `wall_ms` exceeds `60 s` over a 1-hour window.

---

## 3. What this does not do

- Does not defer `tools/tillr-gate/` or `tools/gate/` suites from pre-merge `go-affected`.
- Does not defer non-`drain` subpackages under `tools/tillr-drain/`.
- Does not skip compiling `tools/tillr-drain/drain/*_test.go` before the merge (`go-build` compiles every Go package and test file).
- Does not permanently lock the slow-gate alert threshold or pre-merge boundary; the owner's [`OQ-DFG1`](#why-its-this-way) ruling kept Option C (`DeferredProofPackages` with the `90 s` threshold) while collecting operating data for a future decision.

---

## 4. Current values

Verified at `9b9adc3642447d6a50458f89e9843a5b1d3a8c21`.

| Parameter or path | Value | Defined in | Purpose |
| :--- | :--- | :--- | :--- |
| `DeferredProofPackages` | `github.com/mschulkind-oss/tillr-drain/drain`, `github.com/mschulkind-oss/tillr/scenario` | [`tools/tillr-gate/goaffected/select.go`](../../tools/tillr-gate/goaffected/select.go) | Packages omitted from pre-merge `go-affected` selection |
| `fast-gate-median-slow` threshold | `90000` ms (`90 s`), `24h` window | [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml) | Median fast-gate alert threshold across last 20 runs |
| `fast-gate-run-slow` threshold | `60000` ms (`60 s`), `1h` window | [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml) | Single-run fast-gate alert threshold |
| `ShardThreshold` / `MinShards` | `100` tests / `6` shards | [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) | Minimum test count for sharding and minimum shard count |
| `LimitMS` / `FastTierCapMS` | `9000` ms | [`tools/gate/gate_budget.go`](../../tools/gate/gate_budget.go), [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) | Fast-tier arithmetic admission budget cap |
| `go-test-tillr-drain` timeout | `3600000` ms (`1h`), `-k 6` | [`tools/gate/checks/go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json) | Heavy after-merge suite timeout and shard count |

---

## Why it's this way

| ID | Ruling / Decision | Date | Rationale |
| :--- | :--- | :--- | :--- |
| <a id="OQ-DFG1"></a>[`OQ-DFG1`](#OQ-DFG1) | **Keep Option C — prove all of `github.com/mschulkind-oss/tillr-drain/drain` after the merge (`DeferredProofPackages`), keep `fast-gate-median-slow` at `90 s`, and revisit once more data is collected.** | 2026-11-25, owner | Owner ruled: *"ro DFG1, let's stick wiht C. you think it's a good idea and it's not hurting. we'll collect more info and make another deciison in the future."* Confirms [`D-GR54`](./gate.md#D-GR54) / [`D-GR56`](./gate.md#D-GR56) without altering the `90 s` alert threshold or refactoring `drain` tests. |
| <a id="D-DFG1"></a>D-DFG1 | **Comparative framing of Options A–D for `tillr-drain/drain` pre-merge selection.** | 2026-11-25, designer | Measured four options against `43455fc4`: (A) keeping `drain` pre-merge required raising `fast-gate-median-slow` to `1,200 s` and discarded `25`–`38 min` gates on squash conflicts; (B) splitting pure unit tests (`18` tests, `2.94 s`) from integration tests (`2,077` tests, `3,633.40 s`) required exporting up to `1,509` unexported symbols across `428` white-box files; (C) deferring all of `drain` avoided any `drain` refactor while keeping `go-build` and consumer packages pre-merge; and (D) sound `go/types` + CHA intra-package reachability still selected a median of `1,666` tests (`3,432.59 s`) across recent `drain` commits, requiring `1,200 s`. |
