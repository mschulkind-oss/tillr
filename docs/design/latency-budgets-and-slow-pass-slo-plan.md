---
title: "Latency budgets and the slow-pass alarm: implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-25
tags: [plan, performance, latency, gate, benchmark, watch, drain]
planning-actions: none
depends-on:
  - latency-budgets-and-slow-pass-slo.md
summary: "Five build tasks: the budget table, judge and planner budgets; dispatch and restart budgets; build and test-package budgets; work time with the 3-of-5 slow-pass rule; and the end-to-end delivery test."
next: "Build lb1 and lb4, which are independent; then lb2 and lb3 after lb1, and lb5 after lb4."
vantage:
  status-chip: true
---

# Latency budgets and the slow-pass alarm: implementation plan

**Status:** 2026-12-25. Written against `aeb6262e910d` and corrected against `8019aa970887`. No test or benchmark was run for this plan.

**Design:** [`latency-budgets-and-slow-pass-slo.md`](./latency-budgets-and-slow-pass-slo.md). Every choice of behavior is settled in its [Decision Ledger](./latency-budgets-and-slow-pass-slo.md#decision-ledger), and no task waits on a question.

**Precedence:** the design wins on behavior, the tree wins on fact, and this plan is advice. If a named symbol has moved but does the same job, follow the tree and say so in the commit. Stop and report if a symbol is gone, a new test does not fail in the way described, or the work needs a file no task names.

## Map

| Path | Change | Task |
| :--- | :--- | :--- |
| `tools/tillr-drain/internal/latencybudget/` | New: budget table, sampler, pure judge | `lb1` |
| `tools/tillr-drain/internal/planner/` | New tagged test file | `lb1` |
| `tools/gate/elapsed_time.go`, `tools/gate-timing-declarations.json`, `docs/reference/gate-check-rules.md` | The judge call as a time assertion, the `benchmark` kind and its rule | `lb1` |
| `tools/gate/checks/latency-budget-*.json` | New: five heavy checks and one compile check that runs before the merge | `lb1`, `lb2`, `lb3` |
| `tools/tillr-drain/drain/`, `tools/tillr-drain/keep/` | New tagged test files | `lb2` |
| `tools/tillr-drain/internal/latencybudget/` | New tagged build and package tests | `lb3` |
| `tools/tillr-drain/drain/trigger.go` | Time the idle `select` | `lb4` |
| `tools/tillr-drain/internal/storelog/loop_pass.go`, `tools/tillr-watch/internal/wire/types.go` | Four fields on the pass record | `lb4` |
| `tools/tillr/watch/rules.go` (loading), `tools/tillr/watch/pattern.go` (counting) | The `sample` key | `lb4` |
| `tools/tillr-watch/rules/drain-pass-step-slow.toml`, `tools/tillr-watch/pass_step_slow_rule_test.go`, `tools/tillr-watch/triage_cutover_test.go` | The new rule, its rewritten test and the delivery list | `lb4` |
| `tools/tillr-drain/` root test package | New end-to-end test | `lb5` |
| `yolo-packs/tillr/` | Mirror, written by `just pack-sync` only | all |

## Reuse

- **Judge:** `fastestSample`, `wallTimeWithinBound` and `TestWallTimeWithinBoundFixedDurations` in `tools/tillr/store/critical_path_guard_test.go` show the shape: a pure comparison with a test on fixed durations.
- **Check file:** copy the fields of `tools/gate/checks/constant-time-drain-scale.json`.
- **Planner fixture:** `TestPrincipleZeroDrainHotPathScaleInvariance` in the package `tools/tillr-drain/internal/planner` calls the planner on stores that differ in landed items. The test of the same name in `tools/tillr-drain/drain` covers trunk release, not planning.
- **Restart:** `RestartOpts` in `tools/tillr-drain/keep/restart.go` accepts `BuildCmd`, `DrainBin` and `KeeperBin`. Its `RunCmdFn` runs the build step, so a test can start the clock when that call returns. `keep_test.go` has stub-process helpers.
- **End-to-end test:** `TestShippedRestartUnansweredRuleWithRealProducer` in `tools/tillr-drain` joins a real producer to a shipped rule. Follow its imports.

## Traps

- **`RestartDrain` returns when the keeper process starts**, before the new loop is up. Wait for a `drain.build-started` event with role `drain` that is newer than the restart. If the test polls for it, poll every few milliseconds: the polling delay counts against the budget.
- **The timing scan reads only `_test.go` files and looks for `time.Since`.** It does not see the judge until `lb1` teaches it to. It also refuses a declaration that matches nothing, so add the scan change and the first declaration together.
- **The timing scan refuses a Go test wait shorter than five minutes.** Use `hangGuard` for every wait that can fail.
- **`just tillr-build` writes to `bin` under the durable directory, which the recipe in `.justfile` reads from an environment variable.** Unless the check sets that variable to a private directory, it replaces the live loop's programs.
- **Two gate rules block these tests by default:** `forbid_redundant_builds` and `forbid_explicit_sleep` in `config/tillr/gate-policy.json`. Declare the repeated builds in `tools/gate-timing-declarations.json`. Do not add a sleep.
- **`drain.loop-pass` lives in the telemetry store.** A test that appends it to the main store proves nothing about the live path. `RecordLoopPass` also drops a pass that finishes within a minute of the last record, so space the test's timestamps by more than a minute.
- **The `wait_for_trigger` phase contains work.** `waitForTrigger` calls `finishRunStep` inside it, and `refreshQueueDisposition` too when the loop is idle. Time only the blocked `select`: stop the idle clock first in every `case`, before the stop check, and start it again when the loop goes round.
- **`clear_when` is not how `sample` recovers.** The loader refuses the two together.
- **The evaluator reaches a rule by several routes:** `deriveCached` and `deriveRule` for a store, and `deriveFromSource` for other sources. All of them count through `observe` and `fires` on `condition` in `pattern.go`. Put the `sample` walk there, once.
- **An open `sample` condition can hold fewer than `threshold` matches.** `fires` compares a count today, so it needs the open state as well.
- **`deriveCached` keeps state between evaluations.** The `sample` answer must match a fresh walk from the oldest event still in the window, so test the cached route after events leave the window.
- **A rule's definition is hashed.** Add `sample` to `ruleDefinitionDigestInput` with `omitempty`, so that changing it counts as a changed rule and the hash of every other rule stays the same.
- **`TestArchitecture` in `tools/tillr-drain` limits packages and the `drain/` directory.** Every package under `internal/` needs a `doc.go` with a `// tillr-arch: layer=N imports=...` line. Keep `latencybudget` a leaf that imports only the standard library outside its tests, and never raise a limit. A leaf package whose tests build or test the parent module may also need an entry in `tools/gate/go-test-edges.json`; this applies to `lb3`.
- **Fast checks share one time cap.** The `gate-budget` check adds up every fast check's `budget_ms`. If the compile check does not fit, make it a heavy check with `lane_gate_selects`, as `constant-time-drain-scale` is. Do not raise the cap.

## Tasks

### Task lb1: Add the budget table, the judge and the planner budgets

**Settled, do not re-open:** the check fails when the fastest sample is over budget or when samples are missing. The p95 is printed. There is no second measurement. The scan counts `latencybudget.Judge(` in a test file as a time assertion. The `benchmark` declaration is valid only in a file whose build constraint requires `latencybudget`.

**Check first:** that `go test` for a changed package passes no build tags in the candidate gate, and how `planner.Plan` is given an empty or reused history cache (`PendingHistoryCacheFor` in `pending_cache.go`). `tools/gate/disabled-tests.json` still lists `TestPlanPerformance600Items`, which this package no longer has. Leave that entry alone; it is not part of this task.

**Tests first:** a judge test on fixed durations, with budget `150` ms and `20` required samples:

| Samples | Expected |
| :--- | :--- |
| none | fail |
| `19` samples of `10` ms | fail |
| `20` samples of `151` ms | fail |
| `18` of `10` ms, `2` of `900` ms | pass, `OVER P95` |
| `19` of `10` ms, `1` of `900` ms | pass, no `OVER P95` |
| `20` samples of exactly `150` ms | pass |

- **After:** none
- **Seat:** tricky
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/latencybudget -count=1 -timeout 60s && go -C tools/tillr-drain test -tags latencybudget ./internal/planner -run '^TestLatencyBudgetPlan' -count=1 -v -timeout 300s && go -C tools/gate test . -run 'ElapsedTime|TimingDeclaration' -count=1 -timeout 120s`
- **Criteria:**
  - **c1:** One package holds every budget and sample count in the [design's table](./latency-budgets-and-slow-pass-slo.md#4-five-paths-their-budgets-and-exact-boundaries), and its pure judge passes the fixed-duration cases above without reading a clock.
  - **c2:** Tagged tests call `planner.Plan` itself, cold and warm, on the fixture in [Planning is measured on a store that looks old](./latency-budgets-and-slow-pass-slo.md#planning-is-measured-on-a-store-that-looks-old). Each takes `20` samples and fails when the fastest is over `150` ms.
  - **c3:** `tools/gate/elapsed_time.go` reports an undeclared `latencybudget.Judge(` call in a Go test file. It accepts the kind `benchmark` in a file that requires the `latencybudget` tag and refuses it in any other file. Each of the three has a test. `docs/reference/gate-check-rules.md` states the exception and lists the kind.
  - **c4:** The check `latency-budget-planner` is `tier: heavy`, `exclusive: true` and has no `lane_gate_selects`. One more check, which runs before the merge, runs `go vet -tags latencybudget` over the packages with tagged tests and runs no sample.
  - **c5:** The commit message records the measured fastest and p95 figures, and one failing run with the budget lowered to `1` ns. A path already over budget is added to `tools/gate/disabled-tests.json` by check id, with its budget unchanged.
  - **c6:** Run `just format` and `just pack-sync`, and commit any mirror changes with the implementation.

### Task lb2: Add the dispatch and restart budgets

**Settled, do not re-open:** the clock boundaries in the [design's table](./latency-budgets-and-slow-pass-slo.md#4-five-paths-their-budgets-and-exact-boundaries). Restart excludes the build and starts from an idle loop with no runs.

**Check first:** which functions in `tools/tillr-drain/drain/` claim, stage and start one item. The loop wakes separate stage and launch workers (`signalStageWake` and `signalLaunchWake` in `trigger.go`), so time across them and do not call one of them alone. Let the fake worker report its start through a pipe that the test reads, which needs no polling. Also check that a new loop appends `drain.build-started` before it waits for work. If it does not, stop and report: the end marker would then measure something else.

- **After:** lb1
- **Seat:** tricky
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -tags latencybudget ./drain ./keep -run '^TestLatencyBudget' -count=1 -v -timeout 600s && go -C tools/tillr-drain test . -run '^TestArchitecture$' -count=1 -timeout 60s`
- **Criteria:**
  - **c1:** The dispatch test times `20` dispatches of new items through the loop's own claim, stage and start code with a scripted fake worker, and fails when the fastest is over `1` s.
  - **c2:** The restart test times `5` handoffs through `RestartDrain`, from the return of a build step with nothing to do until the new loop's `drain.build-started` event, and fails when the fastest is over `2` s.
  - **c3:** Both use a throwaway repository and store, stop every process they started on success and on failure, and never read or signal a live loop. A wait that never finishes fails with its own message, after `hangGuard` (five minutes).
  - **c4:** The heavy checks `latency-budget-dispatch` and `latency-budget-restart` follow the settings in lb1 criterion c4. The commit message records the figures and failing runs as in lb1 criterion c5, with the same handling of a path already over budget.
  - **c5:** Run `just format` and `just pack-sync`, and commit any mirror changes with the implementation.

### Task lb3: Add the warm-build and focused-package budgets

**Settled, do not re-open:** warm means a second build of the same commit. Compiling a test package is setup and is not timed. The package list is the one in [the design](./latency-budgets-and-slow-pass-slo.md#the-focused-packages-are-a-declared-list).

**Check first:** how `tillr-build` in `.justfile` chooses its commit. Pass `TILLR_BUILD_UNPROVED` with the full `HEAD` sha, and set the durable directory variable that the recipe reads to a private directory outside `/tmp`. Put both tests in the external package `latencybudget_test`, so that the timing scan sees their calls to the judge.

- **After:** lb1
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -tags latencybudget ./internal/latencybudget -run '^TestLatencyBudget(WarmBuild|FocusedPackages)$' -count=1 -v -timeout 900s`
- **Criteria:**
  - **c1:** The build test runs `just tillr-build` once in setup and then `5` timed times on the same commit, and fails when the fastest is over `5` s. It uses the shared Go cache and its own durable directory, and leaves the live `bin` unchanged.
  - **c2:** The package test compiles each listed package's test binary in setup and runs it `5` times from the package's own directory. It fails, naming the package, when the fastest is over `1` s, the package has no tests, or its tests fail.
  - **c3:** The heavy checks `latency-budget-build` and `latency-budget-packages` follow the settings in lb1 criterion c4, and their `reads` cover every module they build or run. The repeated builds are declared in `tools/gate-timing-declarations.json`.
  - **c4:** The commit message records the figures and failing runs as in lb1 criterion c5, with the same handling of a path already over budget.
  - **c5:** Run `just format` and `just pack-sync`, and commit any mirror changes with the implementation.

### Task lb4: Record work time and alarm on three slow passes in five

**Settled, do not re-open:** the rule keeps its id. It opens at `3` of the newest `5` and clears after `5` clean passes in a row. It is grouped by `global` and delivered as `auto-item` to `triage`. The one-minute recording limit stays. Idle time is measured, not taken from the `wait_for_trigger` phase.

**Check first:** whether a pass blocks for an outside event anywhere other than the `select` in `waitForTrigger`. If it does, time that wait as idle in the same way and name it in the commit message.

**Tests first:** a table over the `sample` walk with `threshold = 3` and `sample = 5`, where `x` is a match and `.` is not, oldest first:

| Events | Expected at the end |
| :--- | :--- |
| `xx` | quiet |
| `xxx` | open |
| `x.x.x` | open |
| `xx...x` | quiet |
| `xxx....` | open |
| `xxx.....` | quiet |
| `xxx.....xxx` | open, as a second episode |

- **After:** none
- **Seat:** tricky
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch -run 'Sample|Rule|CountInWindow' -count=1 -timeout 120s && go -C tools/tillr-drain test ./internal/storelog -count=1 -timeout 60s && go -C tools/tillr-drain test ./drain -run 'IdleTime' -count=1 -timeout 120s && go -C tools/tillr-watch test . -run 'PassStepSlow|Triage' -count=1 -timeout 120s`
- **Criteria:**
  - **c1:** `drain.loop-pass` carries `idle_ms`, `work_ms`, `slowest_work_step` and `slowest_work_step_ms` as [defined in the design](./latency-budgets-and-slow-pass-slo.md#the-loop-records-its-work-time), in both the `storelog` and `wire` types. A unit test covers a long idle wait with short work, no working step, and idle time longer than the elapsed time. A test in `drain/` whose name contains `IdleTime` shows that settling a run during the wait counts as work and that the blocked wait does not.
  - **c2:** `count_in_window` accepts `sample` and passes the table above by every evaluator route. Loading refuses each combination [the design refuses](./latency-budgets-and-slow-pass-slo.md#three-of-the-newest-five-is-a-new-key-not-a-new-pattern), and existing rules without `sample` give unchanged results.
  - **c3:** `drain-pass-step-slow.toml` declares thresholds `plan_ms = 5000` and `work_ms = 10000`, and `threshold = 3`, `sample = 5`, `window = "1h"`. Its header comment, message, `check` and `do` lines name the working step and the action the responder takes.
  - **c4:** `TestDrainPassStepSlowRuleNamesTheStep` is rewritten to the new behavior, including both exact limits staying quiet, an idle pass staying quiet and an older record without `work_ms`. Do not loosen it until it passes. In `triage_cutover_test.go`, move the rule from `wantEscalate` to `wantAutoItem` and correct the counts there.
  - **c5:** Documents that describe the old limit or delivery are corrected: check `docs/design/tillr-watch/declared-rule-thresholds.md` and `docs/design/loop-pass-write-volume.md`. Dated incident text stays as it is.
  - **c6:** Run `just format` and `just pack-sync`, and commit any mirror changes with the implementation.

### Task lb5: Follow a slow pass to one routed notice

**Settled, do not re-open:** the five outcomes in [One test follows a slow pass to its notice](./latency-budgets-and-slow-pass-slo.md#one-test-follows-a-slow-pass-to-its-notice).

**Check first:** how `tillr watch wait --help` selects the `triage` receiver, and whether the command accepts a fixed clock. If it does not, write the passes at times just before now. Do not sleep. Also check how other tests in this module get a program from another module. If the test must build one, build it once in `TestMain`, where the timing scan allows it. Turning the notice into a queue item is existing behavior and is outside this test.

- **After:** lb4
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestShippedSlowPassRuleWithRealProducer$' -count=1 -v -timeout 120s`
- **Criteria:**
  - **c1:** `TestShippedSlowPassRuleWithRealProducer` writes passes only through `RecordLoopPass` into a telemetry store, loads the shipped rule file, and reads notices through the `tillr watch` command.
  - **c2:** It proves all five outcomes: one notice to `triage` on the third breach, no repeat while the episode is open, recovery and a second episode, silence at the exact limits and for idle passes, and a breach when a run is settled during the wait.
  - **c3:** The commit message records that the test fails when the rule file is put back to its version before lb4.
  - **c4:** The test is added to `post_merge_tests` in `config/tillr/gate-policy.json` only if its neighbors with real producers are listed there for the same reason.
  - **c5:** Run `just format` and `just pack-sync`, and commit any mirror changes with the implementation.

## Don't

- Don't time SQL that stands in for the planner. That is the gap this work closes.
- Don't add an up-to-date check to `tillr-build` or `keep --restart` to meet a budget. If the build is too slow, land its check disabled and let the repair decide.
- Don't mark a benchmark `liveness` to satisfy the scan.
- Don't add a time assertion to any untagged test.
