---
title: "Changed-package gate fast return"
status: accepted
stage: CURRENT
verified: 2026-12-01
verified_commit: aca32f8df9326928dd69f962f4405f803cab8f7b
covers:
  - tools/tillr-drain/internal/gatespans/changed_package_attribution.go
  - tools/tillr-drain/drain/trunk.go
  - tools/tillr-drain/drain/test_fix_hold.go
  - tools/tillr-drain/drain/returned.go
  - tools/tillr-drain/drain/obstacle_route.go
  - tools/tillr-drain/drain/gatespans_bridge.go
tags: [tillr, drain, gate, replay, attribution, reference]
summary: "When an ordinary candidate's completed gate failure names every concrete failing test and each maps to a Go package, an adapter test suite, or an explicit narrow check reads set touched by the candidate's diff, the drain skips base replay, keeps the lane worktree, and returns RefusalGate to the builder immediately while preserving pre-existing trunk and flake guards."
vantage:
  status-chip: true
---

# Changed-package gate fast return

**Status:** Verified 2026-12-01 against `aca32f8df9326928dd69f962f4405f803cab8f7b`. Designer's decisions [`D-GCFR1`](#D-GCFR1)–[`D-GCFR3`](#D-GCFR3) (from an operator request) are recorded in [Why it's this way](#why-its-this-way); the owner may overturn any of them.

A **changed-package fast return** *(coined here)* skips the drain's clean-base replay (`Steps.Replay`) and returns a failed gate directly to the builder on its existing warm lane worktree when every failing check names concrete failing test cases and every failing test belongs to a unit touched by the candidate's own diff. Without fast return, a self-inflicted test failure in a non-Go suite or wrapper check blocks the item through a full base replay and releases its lane worktree before the builder can fix the regression.

| Component | Lives in |
| :--- | :--- |
| Diff-to-test attribution (`ChangedPackagesCoverFailingTests`, `AdapterEndingCases`, `AdapterSingleFailingTests`) | `tools/tillr-drain/internal/gatespans` |
| Drain bridge (`changedPackagesCoverFailingTests`) | `tools/tillr-drain/drain` (`gatespans_bridge.go`) |
| Base-replay bypass and open-fixer check (`trunkAlreadyRed`, `judgeTrunkChecks`, `canFastReturnChangedPackages`, `hasOpenFixerOverlappingChecks`, `settleTrunkAlreadyRed`) | `tools/tillr-drain/drain` (`trunk.go`) |
| Single-test flake hold (`holdForOpenTestFix`) | `tools/tillr-drain/drain` (`test_fix_hold.go`) |
| Returned brief failure summary (`gateFailingChecks`, `FailureSummary`) | `tools/tillr-drain/drain` (`returned.go`), `tools/tillr-drain/internal/runhistory` |
| Clean-base obstacle replay escape (`routeObstacle`) | `tools/tillr-drain/drain` (`obstacle_route.go`) |

**Reads with:** [`landing-principles.md`](../design/landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran) (Landing Principle 14), [`test-runner-adapters.md`](../design/test-runner-adapters.md) (`D-TRA1`–`D-TRA2`), [`gate-test-capacity.md`](../design/gate-test-capacity.md), [`repeated-refusal-shared-cause.md`](./tillr-watch/repeated-refusal-shared-cause.md), [`tillr-graph-is-the-path.md`](../design/tillr-graph-is-the-path.md#decision-ledger) ([`OQ-GP7`](../design/tillr-graph-is-the-path.md#decision-ledger)), and [`tillr-utility-contracts.md`](../design/tillr-utility-contracts.md).

---

## 1. Invariants and scope boundaries

Four invariants govern when fast return may skip a base replay:

1. **Complete, concrete attribution across every unproved check.** Every failing check not already proved green on `base_sha` must name one or more concrete failing test cases with zero unattributed compile, setup, crash, missing-target, or truncated-case errors. When any check lacks concrete attribution, `ChangedPackagesCoverFailingTests` returns `false` and `Steps.Replay` runs as usual.
2. **Authoritative Go module package ownership.** When a failing test resolves to a Go package directory under a root, workspace, or nested `go.mod` file, fast return requires a changed path inside that package directory or its `testdata/` tree. Check-level `reads` declarations never override an untouched Go package.
3. **No second non-Go log parser.** Non-Go checks qualify for fast return only through structured [`test-runner-adapters.md`](../design/test-runner-adapters.md) records (`gate.adapter.run-result` via `test_report_ref` or inline `failing_tests` on `gate.verdict.json`) or explicit narrow check `reads` paired with `fork-check: triage` cases. Opaque command output continues to run `Steps.Replay`.
4. **Uncounted return, never a conviction.** Consistent with [Landing Principle 14](../design/landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran), fast return records `RefusalGate` (`drain.refusal` with `step: "gate"`) with no terminal item verdict and no retry-ceiling penalty.

### What this mechanism does not cover

- **Builder `OBSTACLE: trunk` reports:** explicit trunk obstacles enter `trunkAlreadyRed` with `gate.Outcome == ""` and always run `Steps.Replay` on `base_sha`.
- **Unfinished or timed-out gates:** gates with `gate.unfinished` set never fast-return.
- **Special item classes:** trunk fixers (`IsTrunkFixer`), remote-sync items (`IsRemoteSyncItem`), and test-reenabling candidates (`reenablesTests`) never fast-return.
- **Unstructured non-Go commands:** checks whose runners emit only prose without an adapter report or narrow `reads` + triage cases always run `Steps.Replay`.

---

## 2. Fast-return predicate and base-replay bypass

In `trunkAlreadyRed` and `judgeTrunkChecks` (`tools/tillr-drain/drain`), the drain consults cached trunk proof records (`green-<rev>.json` and `progress-<rev>.json`) first. For any remaining unproved checks in `rest`, and before calling `releaseLaneBeforeReplay` or `Steps.Replay`, `canFastReturnChangedPackages` takes the fast-return path (`ReplayOutcome{Rev: base, Known: false}` with source `"changed-package fast return"`) if and only if all of the following hold:

1. **Ordinary completed gate failure:** `gate.Outcome == GateFailed`, `!gate.unfinished`, `!IsRemoteSyncItem`, `!IsTrunkFixer`, and `!candidate.reenablesTests()`.
2. **No overlapping open trunk fixer:** `hasOpenFixerOverlappingChecks` finds no unresolved `fixer-main-*` item in the store whose named checks overlap any check in `rest`. When an open fixer already covers the check, replay and acquittal run instead.
3. **Non-empty candidate diff:** at least one changed repo-relative path exists between `base_sha` and `head_sha` (taken from `gate.CandidateChangedPaths`, `gate.SuspectPaths`, `candidate.CandidateChangedPaths`, or `git diff --name-only`).
4. **Every unproved check is attributed to changed units:** `ChangedPackagesCoverFailingTests` (`tools/tillr-drain/internal/gatespans`) returns `true`.

When fast return triggers, `judgeTrunkChecks` returns before `releaseLaneBeforeReplay`, so the lane worktree stays warm and `settleTrunkAlreadyRed` returns `("", false, nil)` for `verify` to record `RefusalGate` and stage the builder's next attempt.

> [!WARNING]
> Do not run `Steps.Replay` in the background after returning `RefusalGate` to the builder. A background replay doubles test load alongside the builder's next attempt, races against live work on the kept lane worktree, and would require retracting an append-only `drain.refusal` event. Pre-return guards and `OBSTACLE: trunk` handle pre-existing trunk breaks deterministically without background races.

---

## 3. Attribution rules across Go, adapter, and triage checks

`ChangedPackagesCoverFailingTests` (`tools/tillr-drain/internal/gatespans`) indexes Go modules across the root `go.mod`, `go.work` workspace entries, and nested `go.mod` files (`indexRepoGoModules`), reads `gate.verdict.json` check details, and loads declared check `reads` from the run plan or runtime `CheckReads`. Each check in `rest` must satisfy one of two paths:

- **Adapter checks (`test_report_ref`, `failing_tests`, or `unattributed_errors` present on `gate.verdict.json`):** `adapterCheckAttributed` rejects any check with non-empty `unattributed_errors` (either on `gate.verdict.json` or inside the `gate.adapter.run-result` envelope), rejects unknown or unexpected report statuses via `drainmodel.ClassifyCheck` (`tools/tillr/checkresult`), and requires at least one valid failing `AdapterTestID`:
  - For `adapter == "go-test"` with a package suite, `ResolveGoPackageRepoDir` and `GoPackageDirTouched` require a changed path in the package directory or `<pkgDir>/testdata/`.
  - For `file:` suites, the named file (or explicit narrow check `reads`) must cover a changed path.
  - For subproject suites `<workdir>:<test-file>` where `<workdir>` is not `.`, at least one changed path must lie under `<workdir>`; root-workdir or plain suite names require the suite path or explicit narrow check `reads` to cover a changed path.
- **Log-based Go and triage checks:** `logCheckAttributed` rejects any log matching Go build or setup failure lines (`goBuildOrSetupFailLine`), and handles three formats:
  - `go-affected` summaries (`ParseGoAffectedSummary`), requiring every named failing Go package to be touched by `changed`.
  - `fork-check: triage -- ` blocks (`parseCheckTriageCases`), requiring concrete named cases where each location resolves to a touched Go package, a touched file path, or (for `command-line-arguments` or file-backed cases) explicit narrow check `reads`.
  - Go test logs (`ReadGoTestFailures` via `goLogFailuresTouched`), requiring concrete test names with zero truncated or unattributed failures and touched Go packages (or narrow `reads` when file-mode `command-line-arguments` is used).

Whole-tree or omitted `reads` (`"."`, `"./"`, `"*"`, or empty) never qualify as narrow `reads` (`isScopedReads`).

---

## 4. Pre-existing trunk and flake protections

Four recorded protections stand in for the skipped pre-return base replay under [Landing Principle 14](../design/landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran):

1. **Uncounted `RefusalGate` and cross-item shared-cause detection:** `RefusalGate` records `drain.refusal` with `step: "gate"` without recording a terminal item verdict or charging a retry ceiling. If two distinct items hit the same `case` + `assertion` cause without an intervening landing, `drain-repeated-refusal` ([`repeated-refusal-shared-cause.md`](./tillr-watch/repeated-refusal-shared-cause.md)) surfaces the shared cause.
2. **Recorded attribution evidence:** the drain logs `(trunk evidence: base changed-package fast return)` rather than claiming `base_sha` was proved green.
3. **Pre-return zero-subprocess guards:** cached `green-<rev>.json` / `progress-<rev>.json` proof is consulted first; `hasOpenFixerOverlappingChecks` declines fast return when an open `fixer-main-*` already covers a failing check; and `holdForOpenTestFix` (`tools/tillr-drain/drain`, `test_fix_hold.go`) still runs inside `settleTrunkAlreadyRed` when `!reading.Confirmed` to hold a candidate `blocked` with zero `RefusalGate` if an open queue item already owns fixing that single failing test.
4. **Targeted reproduction in `brief.md` plus `OBSTACLE: trunk`:** `gateFailingChecks` (`returned.go`) and `FailureSummary` (`tools/tillr-drain/internal/runhistory`) place exact failing test names, locations, assertions, and single-case reproduction commands into the builder's next brief. If the builder reproduces the failure on unmodified code and reports `OBSTACLE: trunk`, `routeObstacle` (`obstacle_route.go`) calls `trunkAlreadyRed` with `gate.Outcome == ""`, bypassing fast return and running `Steps.Replay` on `base_sha`.

---

## 5. Verification

Targeted unit and loop integration tests in `tools/tillr-drain` cover the mechanism:

- `TestChangedPackagesCoverFailingTestsGoLogs` and `TestChangedPackagesCoverFailingTestsAdapterReportsAndScopedReads` in `tools/tillr-drain/internal/gatespans` (`changed_package_attribution_test.go`) verify Go subpackages, `testdata/`, nested `go.mod` modules, untouched sibling packages under broad `reads`, mixed touched/untouched failures, build/setup failures, `go-affected` summaries, `gate.adapter.run-result` envelopes with and without `unattributed_errors`, and narrow vs. whole-tree `reads`.
- `TestChangedPackageGateFailureStagesNextBuilderRunBeforeBaseReplayEnds`, `TestUntouchedPackageGateFailureBaseReplayDecidesOutcome`, and `TestChangedPackageGateFailureRespectsFixerHoldsAndTrunkObstacle` in `tools/tillr-drain/drain` (`changed_package_fast_return_test.go`) verify immediate builder re-staging with zero `Replay` calls, `Steps.Replay` fallback on untouched packages, open `fixer-main-*` bypass, `holdForOpenTestFix` holds, and `OBSTACLE: trunk` clean-base replay.

---

## Why it's this way

| ID | Ruling | Settled in |
| :--- | :--- | :--- |
| <a id="D-GCFR1"></a>`D-GCFR1` | **Designer's decision (from an operator request); the owner may overturn this.** On an ordinary candidate's completed `GateFailed` when no open `fixer-main-*` overlaps any unproved check and every unproved check names concrete failing tests inside Go packages, adapter subproject suites, or explicit narrow `reads` touched by `base_sha..head_sha`, `judgeTrunkChecks` skips `Steps.Replay` altogether (neither blocking nor running a background replay), keeps the lane worktree, and returns `ReplayOutcome{Rev: base, Known: false}` (`"changed-package fast return"`). | [Fast-return predicate and base-replay bypass](#2-fast-return-predicate-and-base-replay-bypass) |
| <a id="D-GCFR2"></a>`D-GCFR2` | **Designer's decision (from an operator request); the owner may overturn this.** Four recorded protections stand in for the skipped pre-return base replay under Landing Principle 14: uncounted `RefusalGate` with no terminal item verdict, 100% concrete diff-to-unit attribution, pre-return zero-subprocess guards (`green-<rev>.json`, `hasOpenFixerOverlappingChecks`, `holdForOpenTestFix`), and concrete failing-case reproduction paired with `OBSTACLE: trunk` clean-base replay on demand. | [Pre-existing trunk and flake protections](#4-pre-existing-trunk-and-flake-protections) |
| <a id="D-GCFR3"></a>`D-GCFR3` | **Designer's decision (from an operator request); the owner may overturn this.** Non-Go check attribution consumes `gate.adapter.run-result` (`test_report_ref`) and `failing_tests` on `gate.verdict.json` plus explicit narrow check `reads` with `fork-check: triage` cases alongside existing Go test readers across root, workspace, and nested `go.mod` modules, adding no second non-Go log parser. | [Attribution rules across Go, adapter, and triage checks](#3-attribution-rules-across-go-adapter-and-triage-checks) |

---

## Current values

Verified at `aca32f8df9326928dd69f962f4405f803cab8f7b`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Fast-return replay source | `"changed-package fast return"` | `tools/tillr-drain/drain/trunk.go` (`judgeTrunkChecks`) |
| Recorded trunk-evidence string | `"base changed-package fast return"` | `tools/tillr-drain/drain/trunk.go` (`trunkAlreadyRed`) |
| Adapter run-result envelope kind | `"gate.adapter.run-result"` | `tools/tillr-drain/internal/gatespans/changed_package_attribution.go` (`adapterRunResultKind`) |
| Go-affected check IDs | `GoAffectedCheckID` / `"go-affected"` | `tools/tillr-drain/internal/gatespans/changed_package_attribution.go` |
| Failure summary character cap | `4000` (`FailureSummaryMax`) | `tools/tillr-drain/internal/runhistory/refusal_cases.go` |
