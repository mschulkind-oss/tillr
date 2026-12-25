---
title: "Absolute latency budgets run after merge, and a slow pass alarms in minutes"
status: accepted
stage: DECIDED
updated: 2026-12-25
tags: [design, performance, latency, gate, benchmark, watch, drain, slo]
depends-on:
  - constant-time-critical-paths.md
summary: "Absolute time budgets for planning, dispatch, keeper restart, the tillr build and focused test packages, measured by after-merge benchmark checks that never refuse a candidate, plus a 3-of-5 slow-pass watch rule at 5 s of planning or 10 s of work with an end-to-end delivery test."
next: "Build lb1 (budget table, judge and planner budgets) and lb4 (work time and the 3-of-5 rule) from the companion plan; they are independent."
vantage:
  status-chip: true
---

# Absolute latency budgets run after merge, and a slow pass alarms in minutes

**Status:** 2026-12-25. Nothing here is built. Code claims were read at `aeb6262e910d`, and those about the timing scan, the pass record and the watch engine were read again at `8019aa970887`; no path named below has been timed for this design.

> **In short.** A growth check cannot see a path that is slow at every size. `tillr` therefore needs fixed time budgets, measured by benchmarks that run after merge, and a live alarm that fires on the third slow pass instead of waiting for a two-minute one.

**Why it matters.** The filed request reports a `59` second planner run and a `213` second pass that the existing scale check did not catch, and the live rule stays silent below `120` seconds.

**The shape.** One budget table and one pure judge, five after-merge benchmark checks that use them, and one watch rule fed by a new work-time field on the pass record.

**Cost.** The timing rule for gate checks gains one narrow, enforced exception, and the watch engine gains one key.

**Start at [Section 3](#3-the-judge-fails-only-when-every-sample-is-over-budget)**: what makes an absolute time test safe to keep.

**Needs your ruling:** None. Eight designer's decisions ([`D-LB1`](#D-LB1) to [`D-LB8`](#D-LB8)) are in the [Decision Ledger](#decision-ledger); the owner may overturn any of them.

**Reads with:** [the build plan](./latency-budgets-and-slow-pass-slo-plan.md) (tasks and traps), [Constant-time critical paths](./constant-time-critical-paths.md) (the growth checks this complements), [Gate check rules](../reference/gate-check-rules.md) (the timing rule this amends), and [the roadmap](../roadmap.md).

---

## 1. What exists misses a path that is always slow

Three guards watch these paths today, and each has a blind spot.

| Guard | What it does | What it misses |
| :--- | :--- | :--- |
| `TestPrincipleZeroScaleInvariance` in [`critical_path_guard_test.go`](../../tools/tillr/store/critical_path_guard_test.go) | Times six groups of SQL on a store with `100` and one with `100,000` historical events, and compares the two | It never calls `planner.Plan`. A path that is equally slow on both stores passes |
| [`constant-time-drain-scale`](../../tools/gate/checks/constant-time-drain-scale.json), a heavy check | Runs `TestPrincipleZeroDrainHotPathScaleInvariance` in the planner and drain packages. The planner test calls the planner on stores with different numbers of landed items | It compares growth too, so a planner that is slow at every size passes |
| [`drain-pass-step-slow.toml`](../../tools/tillr-watch/rules/drain-pass-step-slow.toml) | Alerts when one recorded pass took over `120000` ms and its slowest step was not waiting | A loop that spends `60` seconds on every pass never alerts |

No planner test has a fixed time limit today. [`plan_perf_test.go`](../../tools/tillr-drain/internal/planner/plan_perf_test.go) logs one elapsed time without judging it and holds a benchmark, `BenchmarkPlan600Items`, with no limit. [`disabled-tests.json`](../../tools/gate/disabled-tests.json) still lists a `TestPlanPerformance600Items`, but the planner package no longer has a test of that name.

The rule's own test, `TestDrainPassStepSlowRuleNamesTheStep` in [`pass_step_slow_rule_test.go`](../../tools/tillr-watch/pass_step_slow_rule_test.go), appends its events to the main store. The running loop writes them to the separate telemetry store instead, so no single test follows a slow pass from the loop's own writer to a delivered notice.

### Terms

- **Pass**: one turn of the scheduling loop in [`tools/tillr-drain`](../../tools/tillr-drain/README.md).
- **Latency budget** *(coined here)*: a fixed time limit for one operation on a stated fixture. It is not the gate's CPU budget for a check, which is a target that fails nothing.
- **p95**: the 95th percentile by nearest rank. Of `20` samples it is the 19th fastest. With fewer than `20` samples it is the slowest one.
- **Recorded pass** *(coined here)*: a pass that has a `drain.loop-pass` record. `RecordLoopPass` in [`loop_pass.go`](../../tools/tillr-drain/internal/storelog/loop_pass.go) writes at most one a minute, so it is a sample of passes and not all of them.
- **Idle time** *(coined here)*: the time a pass spends blocked with nothing to do until something wakes it. It is less than the `wait_for_trigger` phase, which also [contains real work](#the-loop-records-its-work-time).
- **Work time** *(coined here)*: a pass's elapsed time minus its idle time. It is not CPU time: waiting on a lock, the store, Git or a child process counts.
- **Breach** *(coined here)*: a recorded pass with more than `5000` ms in its `plan` phase or more than `10000` ms of work time.

### Non-goals

- Making any path faster. A budget that fails starts that work; it does not do it.
- Refusing a candidate on elapsed time, or waiting for a quiet machine.
- Skipping the build in `tillr-drain keep --restart`. In a source checkout it always builds first, and that stays.
- Replacing the growth checks or the query-plan checks.
- Changing how an alert becomes a queue item.

## 2. The benchmarks run after merge and never refuse a candidate

Standing rules already decide where a time limit may live:

- [Gate check rules](../reference/gate-check-rules.md#a-check-asserts-what-was-recorded-never-elapsed-time) says "Elapsed durations are diagnostics, never pass or fail", and that a case with no other observable "leaves the gate for a benchmark, where duration is the subject".
- [Operating rulings, 3.2](../reference/operating-rulings.md#32-load-invariant-test-budgets-and-machine-readable-profiling) says "Never fail a candidate gate due to host CPU contention or wait for a quiet machine."
- [`OQ-CT5`](./constant-time-critical-paths.md#OQ-CT5) put the wall-time growth suite in the heavy gate, the group of slow checks that runs on a schedule after merge.

Here the duration is the subject, so these are benchmarks. *Designer's decision [`D-LB1`](#D-LB1).*

- **Five checks, one per path**, each `tier: heavy` and `exclusive: true` (it runs with no other check beside it), with no lane selector. They run in the after-merge proof and in `just done`. One check per path means that a failure sets aside only that path's check. The gate rules say that a check whose result depends on its neighbors "is repaired at its cause, not isolated". That rule is for checks whose subject is something else; here the subject is the time itself, which any neighbor changes.
- **The tests carry the Go build tag `latencybudget`.** An ordinary `go test` of the same package, including the one a candidate gate runs, does not compile them.
- **A failure takes the existing path.** The after-merge proof sets the failed check aside and files one repair. This design adds no new handling.
- **A pass may be remembered.** An unchanged set of declared inputs reuses its earlier pass, as other checks do. Each check's `reads` must therefore cover everything its path runs.

### The timing rule gains one named exception

The scan in [`elapsed_time.go`](../../tools/gate/elapsed_time.go) refuses a duration compared with a limit, unless [`gate-timing-declarations.json`](../../tools/gate-timing-declarations.json) lists it as `liveness` or `backlog`. Neither is true of a benchmark. *Designer's decision [`D-LB2`](#D-LB2):* add a third kind, `benchmark`.

The new kind alone is not enough, because the scan would never see these benchmarks. It reads only test files, and looks there for a `time.Since` result compared with a limit. The comparison here is made by the [shared judge](#3-the-judge-fails-only-when-every-sample-is-over-budget), in an ordinary Go file. Nothing would need declaring, and a declaration would be refused as matching nothing. So the change has two parts:

- **A call to the judge counts as a time assertion.** In a Go test file, the scan treats `latencybudget.Judge(` like a direct comparison: without a declaration it is refused. `latencybudget` is the package from [Section 4](#4-five-paths-their-budgets-and-exact-boundaries) and `Judge` is its judge.
- **`benchmark` is accepted only in a file whose build constraint requires `latencybudget`.** In any other file the declaration is refused. The exception therefore cannot spread to ordinary tests by someone adding a line of JSON.

The judge's own unit test sits inside its package and calls `Judge` without the package name, so it needs no declaration. It passes fixed durations and measures nothing. A benchmark that lives in the same directory must use the external test package, `latencybudget_test`, so that its call is seen. The reference page is updated in the same change.

## 3. The judge fails only when every sample is over budget

Each check collects its samples, then passes them to one pure function: budget, required sample count and durations in, verdict out. The function reads no clock. The sampler around it is the only part that runs anything. *Designer's decision [`D-LB3`](#D-LB3).*

| Samples | Verdict |
| :--- | :--- |
| Fewer than the required count, or none | Fail: "measured nothing useful" is not a pass |
| Fastest sample over the budget | **Fail** |
| p95 over the budget, fastest within it | Pass, and print `OVER P95` with both numbers |
| p95 within the budget (equal counts as within) | Pass |

**Why the fastest and not the p95.** The request states its budgets as p95 figures. Load from other processes can only add time, and one burst can push a p95 over a limit when the code has not changed. A failure here sets the check aside until a repair lands, so a false failure removes the guard. If even the fastest sample is over budget, the p95 is over it too, so every failure is a real breach of the stated figure in that run. [`D-CT3`](./constant-time-critical-paths.md#D-CT3) chose the fastest sample for the growth check for the same reason.

Two limits follow, and both are accepted:

- **A regression that slows only some runs does not fail the benchmark.** It prints `OVER P95`. The live rule in [Section 5](#5-the-live-rule-alarms-on-three-slow-passes-in-five) is the guard for that kind.
- **Load that lasts for the whole measurement can still cause a failure.** Running alone and taking many samples makes this less likely, not impossible.

Every run prints the fastest sample, the p95, the budget and the sample count. It also prints the process CPU time and the contents of `/proc/pressure/cpu` when that file is readable. These extra figures help a repairer; they never change the verdict.

**Never:** measure again after a failure, stop sampling early, or raise a budget to make a check pass.

## 4. Five paths, their budgets and exact boundaries

The budget figures come from the request. The fixtures, boundaries and sample counts are *designer's decision [`D-LB4`](#D-LB4)*. All of them live in one table in one Go package, which is the only place a budget is written.

| Path | Budget | Samples | Clock starts | Clock stops |
| :--- | :--- | :--- | :--- | :--- |
| Planning, cold | `150` ms | `20` | Call to `planner.Plan` with an empty history cache | It returns |
| Planning, warm | `150` ms | `20` | Call to `planner.Plan` after one new item event, with the cache from the previous call | It returns |
| Dispatch | `1` s | `20` | The loop begins to claim a ready item | The fake worker process reports that it is running, as its first action |
| Restart handoff | `2` s | `5` | The restart's build step returns | The new loop's `drain.build-started` event, with role `drain`, is in the store |
| Warm build | `5` s | `5` | `just tillr-build` starts | It exits `0` |
| Focused test package | `1` s each | `5` | The compiled test binary starts | It exits `0` |

A step that returns an error, or a build or test that exits nonzero, fails the check at once with its output. It is never counted as a sample. Each wait also has a hang limit of five minutes, which reports "never finished" and not "slow". Five minutes is the repository's `hangGuard`, the shortest wait the timing scan accepts in a Go test. The gate's own watchdog may end a silent check sooner; it reports a stall, which is not a verdict either.

### Planning is measured on a store that looks old

The fixture has `100` active items and `5,000` landed ones, with `100,000` events. Each landed item has a finished run, a retry, a live-run criterion with its passing event, a circuit-breaker diagnosis and a `replaces` edge. [Section 3.7 of the critical-path design](./constant-time-critical-paths.md#37-end-of-pass-readiness-refresh) lists those records because planning reads them and earlier fixtures left them out.

These counts are chosen, not copied from a live store. The benchmark shows that the planner is fast on this shape. The live rule is what shows that it is fast on a real one.

### Dispatch and restart use real processes and fake work

- **Dispatch** covers claiming the item, staging its worktree and starting the worker. The worker is a scripted fake, so no model is called. Each sample uses a new item in a small throwaway repository.
- **Restart** calls the same `RestartDrain` that `tillr-drain keep --restart` calls, with programs built during setup and a build step that has nothing to do. The old loop is idle with no runs. Finishing a pass that is already under way is not part of the handoff.

`drain.build-started` is the end marker because the new loop writes it. Other long-running programs write the same event under their own role, so only role `drain` counts. `RestartDrain` itself returns when the keeper process starts, which is too early. `drain.restart-answer` belongs to a different restart path and must not be used.

### The build is warm, but not skipped

`just tillr-build` has no up-to-date check: it clones, compiles and links up to `11` programs each time. "Warm" means that the same commit was built once during setup, so the Go build cache is full. The check points the build at its own private output directory, so it can never replace the programs a live loop is running.

### The focused packages are a declared list

No list of fast packages was found in the documents read for this design, so the budget table declares one. It holds the packages that own the paths measured here, because those are the ones a builder reruns while changing them:

- `tools/tillr/watch`
- `tools/tillr-drain/internal/planner`
- `tools/tillr-drain/internal/storelog`
- `tools/tillr-drain/internal/telemetrydb`
- `tools/tillr-drain/keep`

Compiling is done in setup and is not timed. A listed package that does not exist or has no tests fails the check. Adding a package is an ordinary change; removing one needs its reason in the commit message.

### A path that is already over budget lands visibly set aside

None of these paths has been measured, so one or more may be over budget on the first day. *Designer's decision [`D-LB5`](#D-LB5):* the check still lands, with the budget unchanged. Its id goes into the tracked list of disabled checks in the same change, and the commit message gives the measured figures. `tillr item sync` already queues a repair for every entry in that list. The repair makes the path faster and removes the entry.

## 5. The live rule alarms on three slow passes in five

### The loop records its work time

A pass that waits ten minutes and then works for twelve seconds has a long wall time, and its slowest step is the wait. Neither figure shows the twelve seconds.

Subtracting the `wait_for_trigger` phase would not show them either, because that phase is not all idle. `waitForTrigger` in [`trigger.go`](../../tools/tillr-drain/drain/trigger.go) starts the phase and then, when the loop is idle, refreshes the readiness snapshot, which can run the whole planner. When a run ends during the wait, it also settles that run through `finishRunStep`. That is the step behind the incident this rule was written for, which took `34` to `671` seconds. Subtracting the phase would hide exactly that time.

*Designer's decision [`D-LB6`](#D-LB6):* the loop measures its idle time directly, and `drain.loop-pass` gains four fields.

| Field | Value |
| :--- | :--- |
| `idle_ms` | Time blocked in the `select` of `waitForTrigger`, from entering it to being woken, summed over the pass. The refresh, the settling of a run and every check made after a wake are not idle |
| `work_ms` | Elapsed time from the start of the pass to its end, minus `idle_ms`, never below `0` |
| `slowest_work_step` | The slowest phase or step, leaving out the `wait_for_trigger` phase; empty if there is none |
| `slowest_work_step_ms` | That step's time; `0` if there is none |

Leaving `wait_for_trigger` out of the slowest step loses nothing: the refresh inside it is timed as `refresh_queue_disposition`, and the settling as `finish_run_step`. `work_ms` starts from the clock and not from `wall_ms`, because a phase inside another phase is counted twice when `wall_ms` is made to equal their sum.

Existing fields keep their meaning. The loop is the only writer. The once-a-minute limit stays: a loop whose passes are all slow is caught by sampling, and writing more often would add store traffic to a loop that is already struggling. A pass of a minute or more is always recorded, because passes run one after another and the limit compares the times at which they end.

### Three of the newest five is a new key, not a new pattern

The watch engine can count matches in a time window or count consecutive matches. Neither means "3 of 5": the first ignores how many good passes lie between, and the second starts again after one good pass. *Designer's decision [`D-LB7`](#D-LB7):* the `count_in_window` pattern gains an optional whole-number key, `sample`.

With `sample = N` and `threshold = K`, the evaluator walks one group's events in the window from oldest to newest, and looks at the newest `N` at each step:

1. The condition **opens** when at least `K` of them match. Fewer than `N` events are enough if `K` match.
2. Once open, it **clears** only when `N` events in a row do not match.
3. It can open again after that, as a new episode.

The gap between opening and clearing stops a loop near the limit from opening an alert again and again. Each evaluation starts the walk again at the oldest event still in the window. The answer therefore depends only on those events, and a restart of the watcher does not change it. The evaluator stays the only writer of episodes.

- A rule without `sample` behaves exactly as it does now.
- Loading a rule refuses `sample` on any other pattern, below `threshold`, or together with `distinct_by` or `clear_when`. Each of those would give it a second meaning.
- `{{count}}` in the message is the number of matches among the newest `N`.
- When the matches that opened the condition leave the window and those still in it would not open it, the condition ends, as it does for other windowed rules. This also covers a loop that stops recording.

### The rule itself

The rule keeps its id, `drain-pass-step-slow`, so existing references and overrides by id still find it.

| Setting | Value | Reason |
| :--- | :--- | :--- |
| Breach | `event.phases_ms.plan > 5000` or `event.work_ms > 10000` | The two limits in the request |
| Count | `3` of the newest `5` recorded passes, within `1h` | One slow pass is not a trend. Three take at least about two minutes to record |
| Grouped by | `global` | Grouping by step, as now, would split one slow stretch into several counts. Grouping by session would restart the count at each restart |
| Message names | The latest slowest working step and its time, the plan time and the work time | The responder needs the step, even though the count no longer depends on it |
| Delivery | `auto-item` to `triage` | See below |

An older record without `work_ms` can still breach on its plan time and never matches on work time. An alert that is open under the old per-step grouping resolves once the new rule is evaluated. A repository that overrides the old `wall_ms` threshold must change to the new names, `plan_ms` and `work_ms`; loading refuses a threshold that no expression uses.

### Who acts on the alarm

[Operating rulings, 3.10](../reference/operating-rulings.md#310-every-alarm-names-its-responder-or-it-is-not-an-alarm) requires a named responder. *Designer's decision [`D-LB8`](#D-LB8):* delivery changes from waking the operator session to filing work.

- **Agent:** triage receives the notice and files or links one queue item; a build worker takes that item.
- **Instructions:** read the newest pass records, compare them with process CPU time, profile the named step on a copy of the store, and find the code that spent the time.
- **Authority:** an ordinary lane. It may change code and tests, and it may not raise these limits.
- **Action:** bound that step's cost, or link the alert to the open item that already owns it.

[Operating rulings, 3.3](../reference/operating-rulings.md#33-alerts-link-to-items-and-force-investigation) already describes this route: "Fixable alerts auto-file a deduplicated queue item and stay quiet until the item completes, stalls, blocks, or the fault recurs." A limit this much lower will be crossed more often, and [ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) keeps the operating session for exceptions.

### One test follows a slow pass to its notice

The test writes passes with the loop's own `RecordLoopPass` into a real telemetry store, loads the shipped rule file, and reads notices through the `tillr watch` command. It uses fixed timestamps and no sleeps. It must show that:

1. two breaches produce no notice, and the third produces exactly one, addressed to `triage` and naming the step;
2. further breaches produce no second notice and no second episode;
3. five clean passes resolve the episode, and three new breaches open a new one with one new notice;
4. passes at exactly `5000` ms of planning and `10000` ms of work stay quiet, and so do passes that were idle for ten minutes and worked for one second;
5. passes that spent `12` seconds settling a run inside `wait_for_trigger` count as breaches, and the notice names `finish_run_step`.

## 6. Alternatives

| Alternative | Verdict |
| :--- | :--- |
| Fail a candidate when it is over budget | Rejected: standing rulings forbid it, and load from other lanes would refuse good work |
| Fail when the p95 is over budget | Rejected: one burst of load would set the guard aside. The figure is printed instead |
| Budget CPU time instead of elapsed time | Rejected as the verdict: it hides lock, Git and disk waits, which are part of these paths. It is printed as a diagnostic |
| Only lower the live rule, with no benchmarks | Rejected: it reports a regression only after a real loop is slow |
| Have the loop write a "breaches in the last five" field | Rejected: the count would reset at restart, and each future rule would need its own field |
| Use `count_in_window` with `3` matches in an hour | Rejected: three slow passes among sixty good ones would alarm |
| Compute work time as `wall_ms` minus the `wait_for_trigger` phase | Rejected: that phase includes the readiness refresh and the settling of finished runs, so the slowest known passes would look idle |
| Record every breaching pass, ignoring the one-minute limit | Rejected: only breaches would be over-sampled, so "3 of 5" would no longer describe the loop |

## 7. Risks

| Risk | Mitigation |
| :--- | :--- |
| A benchmark fails from lasting load and is set aside | It runs alone and judges the fastest sample. The repair sees CPU time and pressure figures from the failed run |
| The tagged tests stop compiling, unnoticed until after merge | A check that runs before the merge compiles them with `go vet -tags latencybudget` and runs none of them |
| The planner fixture misses a kind of record that is slow in real use | The live rule catches it, and its repair adds that record to the fixture |
| The new rule alarms at once on a busy store | It is one episode and one item until the loop recovers |
| The build check fills the disk | Each sample removes its own durable directory; the shared Go cache is reused |

## 8. What done looks like

- `just done` lists five `latency-budget-*` checks. Each prints fastest, p95, budget and sample count. No candidate gate runs a sample.
- Lowering any one budget to `1` ns in the table makes that path's check fail and names the path. The builder shows this once and does not commit it.
- An ordinary test file that calls the judge is refused, with or without a `benchmark` declaration.
- `tillr watch lint` accepts the shipped rules. A stretch of slow passes gives one notice to `triage` after the third recorded breach.
- The end-to-end test in [Section 5](#one-test-follows-a-slow-pass-to-its-notice) passes, and it fails if the rule is put back to `120` seconds.

## Decision Ledger

All rows are designer's decisions made on 2026-12-25. None is an owner ruling, and the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-LB1"></a>`D-LB1` | Designer's decision: five exclusive heavy checks behind a build tag; after merge only, never on a candidate | 2026-12-25 | [Section 2](#2-the-benchmarks-run-after-merge-and-never-refuse-a-candidate) | No |
| <a id="D-LB2"></a>`D-LB2` | Designer's decision: the timing scan counts a call to the judge as a time assertion, and a `benchmark` declaration is accepted only in files that require the build tag | 2026-12-25 | [Section 2](#the-timing-rule-gains-one-named-exception) | No |
| <a id="D-LB3"></a>`D-LB3` | Designer's decision: fail when the fastest sample is over budget; print the p95; no second measurement | 2026-12-25 | [Section 3](#3-the-judge-fails-only-when-every-sample-is-over-budget) | No |
| <a id="D-LB4"></a>`D-LB4` | Designer's decision: fixtures, clock boundaries, sample counts and the focused package list | 2026-12-25 | [Section 4](#4-five-paths-their-budgets-and-exact-boundaries) | No |
| <a id="D-LB5"></a>`D-LB5` | Designer's decision: a path over budget on the first day lands disabled in the tracked list, with its budget unchanged | 2026-12-25 | [Section 4](#a-path-that-is-already-over-budget-lands-visibly-set-aside) | No |
| <a id="D-LB6"></a>`D-LB6` | Designer's decision: the loop times its idle wait directly, and the pass record carries idle time, work time and the slowest working step; the one-minute limit stays | 2026-12-25 | [Section 5](#the-loop-records-its-work-time) | No |
| <a id="D-LB7"></a>`D-LB7` | Designer's decision: `sample` on `count_in_window` opens at K of the newest N and clears after N clean events | 2026-12-25 | [Section 5](#three-of-the-newest-five-is-a-new-key-not-a-new-pattern) | No |
| <a id="D-LB8"></a>`D-LB8` | Designer's decision: the slow-pass alarm is grouped globally and files work through `triage` | 2026-12-25 | [Section 5](#who-acts-on-the-alarm) | No |
