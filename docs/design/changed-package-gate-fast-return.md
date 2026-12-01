---
title: "A candidate failing only in packages it changed returns to its builder without waiting for a base replay"
status: in-review
stage: BUILT
stage-since: 2026-11-30
created: 2026-11-30
updated: 2026-11-30
tags: [tillr, drain, gate, replay, attribution, design]
summary: "When an ordinary candidate's failed gate names every concrete failing test and each belongs to a Go package, adapter test suite, or explicit check reads path set touched by the candidate's diff, the drain skips Steps.Replay and returns the refusal to the builder at once while keeping the lane and preserving pre-existing flake and trunk-break escapes under Landing Principle 14."
vantage:
  status-chip: true
---

# A candidate failing only in packages it changed returns to its builder without waiting for a base replay

**Author:** Agent
**Date:** 2026-11-30
**Status:** In Review
**Needs your ruling:** None — the [Decision Ledger](#decision-ledger) holds three designer's decisions ([`D-GCFR1`](#D-GCFR1), [`D-GCFR2`](#D-GCFR2), [`D-GCFR3`](#D-GCFR3)) answering an operator request, which the owner may overturn.

---

<!-- vantage: block emphasis=strong tone=note -->
> **Executive summary.** On 2026-11-27 at 02:15 ET in a consumer repository, three candidates failed their gate on tests inside the packages their own diffs changed, yet each waited through a 7-minute whole-check base replay before returning to its builder. Under [`D-GCFR1`](#D-GCFR1), when an ordinary candidate's red gate names every concrete failing test and each maps to a Go package, an adapter test suite ([`test-runner-adapters.md`](./test-runner-adapters.md) `D-TRA1`–`D-TRA2`), or an explicit narrow `reads` path set touched by `base_sha..head_sha` — with no open `fixer-main-*` repair covering the check — the drain skips `Steps.Replay` altogether (neither blocking on it nor running a background replay) and returns `RefusalGate` to the builder immediately while keeping the lane worktree. [`D-GCFR2`](#D-GCFR2) states the four recorded pieces of evidence that replace the skipped replay under [Landing Principle 14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran), and [`D-GCFR3`](#D-GCFR3) reuses structured adapter reports alongside existing Go test readers without adding a second non-Go log parser.

---

## 1. Problem and Terms

### Terms

- **Drain** (`tillr-drain`, [`loop.go`](../../tools/tillr-drain/drain/loop.go)): the queue coordinator that dispatches items onto isolated Git worktree lanes, gates candidates, and lands or returns them.
- **Gate** (`tillr-gate`, [`tillr-utility-contracts.md`](./tillr-utility-contracts.md)): the verifier that executes repository checks against a candidate commit and writes `<runDir>/gate.verdict.json`.
- **Builder** (or **lane worker**): the isolated agent or command run building one item on a lane.
- **Trunk**: the repository's target branch (`refs/heads/main` by default).
- **Base replay** (`Steps.Replay` in [`steps.go`](../../tools/tillr-drain/drain/steps.go), driven by `trunkAlreadyRed` and `judgeTrunkChecks` in [`trunk.go`](../../tools/tillr-drain/drain/trunk.go)): re-running a candidate's failing checks on a clean detached checkout of `base_sha` (and `trunk` tip when trunk advanced) to test whether the failure was already on the trunk before the candidate ran.
- **Trunk proof** (`refs/tillr/green/main` and `green-<rev>.json`, [`trunk-proof-survives-restart.md`](./trunk-proof-survives-restart.md)): cached whole-commit check passes that already let `judgeTrunkChecks` answer `base` without a replay when the failing check passed on `base_sha`.
- **Changed-package fast return** *(coined here)*: returning an ordinary candidate's `GateFailed` outcome to its builder immediately — skipping `Steps.Replay` and keeping the lane — when every failing check names a complete, concrete set of failing tests and every failing test belongs to a package, suite, or explicit narrow `reads` path set touched by `base_sha..head_sha`.

### What happened on 2026-11-27

In [`trunk.go`](../../tools/tillr-drain/drain/trunk.go) (`trunkAlreadyRed` and `judgeTrunkChecks`), any red gate check not already covered by a cached trunk proof enters `Steps.Replay` on `base_sha`:

1. For Go checks whose output names concrete failing tests, `ReplayGoCheck` in [`replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go) runs `go test -run ^(...)$` on only the named failing packages and tests, finishing in seconds.
2. For any non-Go check — or any Go check invoked through a wrapper that `ProcessSteps.Replay` cannot narrow to single Go test cases — `ProcessSteps.Replay` runs the entire check command on `base_sha`.

On 2026-11-27 at 02:15 ET in a consumer repository, three candidates failed their gate on tests inside the packages their own diffs modified, and each waited the full 7-minute whole-check base replay before the drain recorded `RefusalGate` and staged the builder's next attempt. Even when `releaseLaneBeforeReplay` ([`loop.go`](../../tools/tillr-drain/drain/loop.go)) frees the lane slot for sibling items during a slow replay, the failing item itself sits in `gate-replay` for the full replay duration and loses its warm lane checkout before its builder can fix a regression in the exact package it just edited.

---

## 2. When a Failed Gate Returns Immediately, and Why Base Replay Is Skipped

This section settles [`D-GCFR1`](#D-GCFR1) as a designer's decision answering the operator request; the owner may overturn it.

### Exact fast-return predicate (`D-GCFR1`)

In `trunkAlreadyRed` and `judgeTrunkChecks` ([`trunk.go`](../../tools/tillr-drain/drain/trunk.go)), after consulting cached trunk proof records for `base_sha` and **before** calling `candidate.releaseLaneBeforeReplay` or `Steps.Replay`, the drain takes the changed-package fast-return path (`ReplayOutcome{Rev: base, Known: false}`, recorded evidence `"base changed-package fast return"`) if and only if every condition below holds:

1. **Ordinary completed gate failure:** `gate.Outcome == GateFailed`, `!gate.unfinished` (not a stalled or timed-out check), `!IsRemoteSyncItem(candidate.ItemID)`, `!IsTrunkFixer(candidate.ItemID)`, and `!candidate.reenablesTests()`. Explicit `OBSTACLE: trunk` reports from a builder enter `trunkAlreadyRed` with `gate.Outcome == ""` ([`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go)) and therefore **never** fast-return.
2. **Non-empty candidate diff:** `git diff --name-only base_sha head_sha` names at least one repo-relative path.
3. **No open trunk fixer for any remaining unproved check:** no unresolved `fixer-main-*` item in the store already names or overlaps any check in `rest` (`hasOpenFixerOverlappingChecks` in [`trunk.go`](../../tools/tillr-drain/drain/trunk.go)). When an open trunk fixer already covers the check, replay and acquittal run so the candidate is not asked to repair a known trunk break.
4. **Complete, concrete test attribution on every failing check:** for *every* unproved failing check in `rest`, the check's structured adapter report ([§4](#4-building-on-test-runner-adapters-without-a-second-reader)) or existing Go/triage check log names one or more concrete failing test cases, with zero unattributed compile, setup, crash, missing-target, or truncated-case errors.
5. **Every failing test's unit is touched by `base_sha..head_sha`:**
   - **Go module package (authoritative):** when a failing test resolves to a Go package directory `<pkgDir>` under a root, workspace, or nested `go.mod` (`IndexGoModulesTree` and `ResolveGoPackageRepoDir` in [`changed_package_attribution.go`](../../tools/tillr-drain/internal/gatespans/changed_package_attribution.go)), at least one changed file has `path.Dir(file) == <pkgDir>` or lies under `<pkgDir>/testdata/`. Check-level `reads` never overrides an untouched Go package: editing `pkg/changed/calc.go` and failing in `pkg/untouched` within the same module check **always** runs the base replay.
   - **Adapter test suite (`D-TRA2`):** for a non-Go check carrying `gate.adapter.run-result` or `failing_tests` on `gate.verdict.json`, a `suite` with a subproject `<workdir>:<test-file>` (`workdir != "."`) requires at least one changed path under `<workdir>`; a root-workdir or `file:` suite requires either the suite file itself or an explicit narrow check `reads` path set to cover a changed path.
   - **Explicit narrow check `reads`:** when a check names concrete failing test cases without a Go module package or subproject `workdir` (such as file-mode `go test` reporting `command-line-arguments` or a check-declared `fork-check: triage` block), fast return applies only when the check explicitly declares narrow `reads` prefixes (excluding omitted `reads` or whole-tree `"."`, `"./"`, and `"*"`) and `fixer.ReadsCoverPath` ([`fixer.go`](../../tools/tillr-drain/fixer/fixer.go)) matches at least one changed path.

When any check in `rest` fails any condition above — an untouched sibling package, a mixed failure spanning a changed and an untouched package, a build error, an opaque exit code, or an open `fixer-main-*` — `ChangedPackagesCoverFailingTests` returns `false`, `releaseLaneBeforeReplay` releases the lane as before, and `Steps.Replay` decides the outcome.

### Why `Steps.Replay` is skipped rather than run in the background (`D-GCFR1`)

The operator request asked whether the base replay should be skipped after fast return or still run in the background and correct the record if `base_sha` is red too. Skipping `Steps.Replay` altogether wins over a background replay on all four operational axes:

| Axis | Option A — Skip `Steps.Replay` ([`D-GCFR1`](#D-GCFR1), chosen) | Option B — Run `Steps.Replay` in the background and retroactively amend |
| --- | --- | --- |
| **Compute & memory under load** | Zero replay subprocesses on obvious self-inflicted package regressions; frees gate/replay slots for sibling landings ([`gate-test-capacity.md`](./gate-test-capacity.md)). | Still pays the full 7-minute whole-check replay on every changed-package typo, doubling test load alongside Attempt 2's own gate run. |
| **Attempt 2 race & mid-run cancellation** | Attempt 2 runs undisturbed on the kept warm lane worktree with no racing background examiner mutating item state underneath it. | While the 7-minute replay runs, Attempt 2 is already editing and gating; a late red replay must either kill a live worker run or discard work that may have already passed. |
| **Store & refusal-event invariants** | Append-only `drain.refusal` (`step: "gate"`) is written once with truthful evidence (`"base changed-package fast return"`). | Requires retroactive retraction of a committed `drain.refusal` event and transition of an `in-run` item to `blocked` behind `fixer-main-<sha>`, adding a new state-machine hazard. |
| **Recovery when `base_sha` truly was red** | Handled deterministically without background races: cached `fixer-main-*` and `holdForOpenTestFix` catch known breaks up front, and if the builder reproduces a failure on clean code and reports `OBSTACLE: trunk`, `routeObstacle` runs the clean-base replay on demand ([§3](#3-what-evidence-stands-in-for-the-base-replay-under-landing-principle-14)). | Saves at most one builder diagnostic turn on the rare coincidence where an unrecorded trunk break sits inside the exact package the candidate simultaneously edited. |

---

## 3. What Evidence Stands In for the Base Replay Under Landing Principle 14

This section settles [`D-GCFR2`](#D-GCFR2) as a designer's decision answering the operator request; the owner may overturn it.

[Landing Principle 14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran) (owner rulings 2026-11-17 and 2026-11-21) establishes that a red gate is a suspect rather than a conviction: a candidate must not be convicted — its item closed, faulted, or charged a terminal verdict — for a pre-existing failure or flake on the trunk. Because a test inside a package the candidate edited can still be an old flake or an unproved trunk break, four recorded pieces of evidence stand in for the skipped pre-return base replay under [`D-GCFR2`](#D-GCFR2):

1. **An uncounted gate return (`RefusalGate`), never a conviction:** `settleTrunkAlreadyRed` returns `("", false, nil)` and `verify` records `RefusalGate` (`drain.refusal` with `step: "gate"`), keeping the item in `in-queue` on its existing warm lane with **no** terminal item verdict (`tillr-item verdict record` is not called) and **no** retry-ceiling charge against the item (owner ruling MQ1 in [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), 2026-11-17). In addition, `drain-repeated-refusal` in [`repeated-refusal-shared-cause.md`](../reference/tillr-watch/repeated-refusal-shared-cause.md) fires only when distinct items share the same concrete `case` + `assertion` cause (`refusal_causes`), so an isolated self-inflicted failure never pages the operator, while a real cross-item flake in a shared package surfaces immediately across two items.
2. **Complete diff-to-package attribution recorded on the run:** `ChangedPackagesCoverFailingTests` verifies from the run's committed diff (`base_sha..head_sha`) and structured test records/logs that **100% of failing checks and 100% of failing test cases** sit inside Go packages, adapter suites, or narrow `reads` sets the candidate itself modified, with zero unattributed errors. The loop logs `(trunk evidence: base changed-package fast return)` rather than claiming `base` was proved green.
3. **Zero-subprocess pre-existing trunk and flake guards before returning:** three independent checks still run *before* `RefusalGate` is recorded:
   - **Cached trunk proof (`green-<rev>.json` / `progress-<rev>.json`):** consulted first in `judgeTrunkChecks`; any check already proved green on `base_sha` needs no substitute.
   - **Open `fixer-main-*` check bypass (`hasOpenFixerOverlappingChecks`):** if an open trunk fixer already names or overlaps a failing check, fast return is declined so replay and [`OQ-GP7`](./tillr-graph-is-the-path.md#decision-ledger) (2026-11-18) acquittal hold the candidate behind the fixer instead of blaming the builder.
   - **Open single-test flake hold (`holdForOpenTestFix` in [`test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go)):** runs inside `settleTrunkAlreadyRed` whenever `!reading.Confirmed`, including after a changed-package fast return. If an open item in the queue already owns fixing that single flaky test (via Go log or adapter report), the candidate is held `blocked` behind that item with **zero** `RefusalGate` recorded and is automatically rebased and re-gated without a new builder run once the flake fix lands.
4. **Targeted reproduction in the returned brief plus the `OBSTACLE: trunk` clean-base replay escape:** `gateFailingChecks` ([`returned.go`](../../tools/tillr-drain/drain/returned.go)) and `FailureSummary` ([`refusal_cases.go`](../../tools/tillr-drain/internal/runhistory/refusal_cases.go)) place the exact failing test names, file locations, assertion messages, and single-case reproduction commands into Attempt 2's staged `brief.md`. If the builder runs that single case against unmodified logic and finds a pre-existing flake or trunk break, reporting `OBSTACLE: trunk` routes through `routeObstacle` ([`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go)) with `gate.Outcome == ""`, which **bypasses** fast return, runs the clean-base `Steps.Replay` on `base_sha`, files or attaches `fixer-main-<sha>`, and acquits the item (`drain.refusal` with `step: "trunk-already-red"`).

---

## 4. Building on Test Runner Adapters Without a Second Reader

This section settles [`D-GCFR3`](#D-GCFR3) as a designer's decision answering the operator request; the owner may overturn it.

[`test-runner-adapters.md`](./test-runner-adapters.md) (`D-TRA1`–`D-TRA2`, stage `DESIGN`, waiting on [`OQ-TRA1`](./test-runner-adapters.md#OQ-TRA1)–[`OQ-TRA3`](./test-runner-adapters.md#OQ-TRA3)) defines the single runner-independent contract by which non-Go checks (`vitest`, `pytest`, `cargo-test`, `junit-xml`, `go-test`) emit structured test results:

- Each adapted check writes a `gate.adapter.run-result` `record.Envelope` (`test_report_ref` on `gate.verdict.json`) containing `tests[]` (`id: {adapter, suite, case[], variant}`, `outcome`, `failure_kind`, `where`, `message`, `reproduce`) and `unattributed_errors[]`, alongside optional inline `failing_tests` on `gate.verdict.json`.
- Under [`D-GCFR3`](#D-GCFR3), `ChangedPackagesCoverFailingTests`, `AdapterEndingCases`, and `AdapterSingleFailingTests` in [`changed_package_attribution.go`](../../tools/tillr-drain/internal/gatespans/changed_package_attribution.go) consume those exact `D-TRA1`–`D-TRA2` fields (classifying `status` and `outcome` words exclusively through `drainmodel.ClassifyCheck` in [`classify.go`](../../tools/tillr/checkresult/classify.go)) plus the tree's existing Go and `fork-check: triage` readers (`ReadGoTestFailures`, `ParseGoAffectedSummary`, `ParseTriageGoTests`).
- No non-Go stdout/stderr log parser is added to `tillr-drain`. A check whose runner produces only unstructured prose — and neither writes a `gate.adapter.run-result` envelope nor declares narrow `reads` with concrete `fork-check: triage` cases — continues to run `Steps.Replay` until it adopts an adapter under [`test-runner-adapters.md`](./test-runner-adapters.md).

---

## 5. Verification

The implementation in [`changed_package_attribution.go`](../../tools/tillr-drain/internal/gatespans/changed_package_attribution.go), [`trunk.go`](../../tools/tillr-drain/drain/trunk.go), [`loop.go`](../../tools/tillr-drain/drain/loop.go), [`returned.go`](../../tools/tillr-drain/drain/returned.go), and [`test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go) is verified by:

- Unit attribution matrix in [`changed_package_attribution_test.go`](../../tools/tillr-drain/internal/gatespans/changed_package_attribution_test.go) (`TestChangedPackagesCoverFailingTestsGoLogs` and `TestChangedPackagesCoverFailingTestsAdapterReportsAndScopedReads`): touched Go subpackages, `testdata/` fixtures, nested `go.mod` modules outside `tools/`, root Go packages, untouched sibling Go packages under broad `reads`, mixed touched/untouched failures, `[build failed]` / truncated / unnamed panics, `go-affected` summaries, `gate.adapter.run-result` envelopes with and without `unattributed_errors`, and narrow vs. whole-tree `"."` `reads`.
- End-to-end fast-return staging test in [`changed_package_fast_return_test.go`](../../tools/tillr-drain/drain/changed_package_fast_return_test.go) (`TestChangedPackageGateFailureStagesNextBuilderRunBeforeBaseReplayEnds`): fails a candidate's gate in a Go package, an adapter `vitest` suite, and an explicit-`reads` check touched by the candidate's diff while `releaseReplay` remains unclosed, asserting `Replay` calls equal `0` and Attempt 2's builder run is staged (with the failing case in `brief.md`) before any base replay ends.
- End-to-end untouched-package replay test in [`changed_package_fast_return_test.go`](../../tools/tillr-drain/drain/changed_package_fast_return_test.go) (`TestUntouchedPackageGateFailureBaseReplayDecidesOutcome`): fails a candidate's gate in `example.com/consumer/pkg/untouched` when the candidate changed `pkg/changed/calc.go`, asserting `Steps.Replay` runs on `base_sha` while holding the candidate out of dispatch and decides both outcomes — acquitting behind `fixer-main-<sha>` when `base_sha` is red and recording `RefusalGate` for Attempt 2 when `base_sha` is green.
- Pre-existing fixer and obstacle controls in [`changed_package_fast_return_test.go`](../../tools/tillr-drain/drain/changed_package_fast_return_test.go) (`TestChangedPackageGateFailureRespectsFixerHoldsAndTrunkObstacle`): verifies open `fixer-main-*` check bypass, open single-test flake hold (`holdForOpenTestFix`) with zero `RefusalGate`, and clean-base replay on `OBSTACLE: trunk`.

---

## Decision Ledger

| ID | Decision | Date | Settled in | Built |
| --- | --- | --- | --- | --- |
| <a id="D-GCFR1"></a>`D-GCFR1` | **Designer's decision (from an operator request); the owner may overturn this.** On an ordinary candidate's completed `GateFailed` (`!gate.unfinished`, non-fixer, non-remote-sync, not test-reenabling), when no open `fixer-main-*` overlaps any remaining unproved check and every unproved check names concrete failing test cases (zero unattributed errors) whose authoritative Go package, adapter subproject suite, or explicit narrow `reads` path set is touched by `base_sha..head_sha`, `judgeTrunkChecks` skips `Steps.Replay` altogether (neither blocking nor running a background replay), keeps the lane worktree, and returns `ReplayOutcome{Rev: base, Known: false}` (`"changed-package fast return"`) so the candidate returns to its builder immediately. | 2026-11-30 | [§2](#2-when-a-failed-gate-returns-immediately-and-why-base-replay-is-skipped) | [`trunk.go`](../../tools/tillr-drain/drain/trunk.go), [`loop.go`](../../tools/tillr-drain/drain/loop.go), [`changed_package_fast_return_test.go`](../../tools/tillr-drain/drain/changed_package_fast_return_test.go) |
| <a id="D-GCFR2"></a>`D-GCFR2` | **Designer's decision (from an operator request); the owner may overturn this.** Four recorded pieces of evidence stand in for the skipped pre-return base replay under [Landing Principle 14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran): (1) `RefusalGate` is an uncounted return with no terminal item verdict; (2) 100% concrete diff-to-unit attribution recorded as `"base changed-package fast return"`; (3) pre-return zero-subprocess guards (`green-<rev>.json` proof, open `fixer-main-*` check bypass, and `holdForOpenTestFix` single-test hold); and (4) concrete failing-case reproduction in the returned `brief.md` paired with `OBSTACLE: trunk` clean-base replay on demand. | 2026-11-30 | [§3](#3-what-evidence-stands-in-for-the-base-replay-under-landing-principle-14) | [`trunk.go`](../../tools/tillr-drain/drain/trunk.go), [`test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go), [`returned.go`](../../tools/tillr-drain/drain/returned.go) |
| <a id="D-GCFR3"></a>`D-GCFR3` | **Designer's decision (from an operator request); the owner may overturn this.** Non-Go check attribution builds exclusively on [`test-runner-adapters.md`](./test-runner-adapters.md) (`D-TRA1`–`D-TRA2`: `gate.adapter.run-result` via `test_report_ref` and `failing_tests` on `gate.verdict.json`) plus explicit narrow check `reads` with concrete triage cases, alongside existing Go test readers across root, workspace, and nested `go.mod` modules — adding no second non-Go log parser. | 2026-11-30 | [§4](#4-building-on-test-runner-adapters-without-a-second-reader) | [`changed_package_attribution.go`](../../tools/tillr-drain/internal/gatespans/changed_package_attribution.go), [`changed_package_attribution_test.go`](../../tools/tillr-drain/internal/gatespans/changed_package_attribution_test.go) |
