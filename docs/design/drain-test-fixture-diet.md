---
title: "Drain tests keep real Git where they assert Git, and stop paying for it elsewhere"
status: accepted
stage: DECIDED
stage-since: 2026-12-25
updated: 2026-12-27
tags:
  - tillr
  - drain
  - testing
  - performance
  - fixtures
  - design
summary: "Makes shared setup in tools/tillr-drain/drain tests cheaper for every caller, moves only a named list of test cases off per-test Git work, and measures CPU before and after with identical commands. The 15-30 CPU-minute reduction is a measured target, never a reason to drop an assertion."
depends-on:
  - ../reference/operating-rulings.md
  - ../reference/load-invariant-test-budgets-and-slowness-profiling.md
  - ./drain-subpackages-and-parallel-tests.md
related:
  - ./affected-test-cpu-profile-evidence.md
  - ./drain-parallel-loop-test-deflake.md
vantage:
  status-chip: true
---

# Drain tests keep real Git where they assert Git, and stop paying for it elsewhere

**Status:** 2026-12-27. Nothing built. Original evidence read at `0842e8647f35`; refreshed at `902b1c6c96c9`. The owner's ruling [`R-DFD1`](#R-DFD1) is quoted in the [Decision Ledger](#6-decision-ledger). [`D-DFD1`](#D-DFD1) through [`D-DFD5`](#D-DFD5) are the designer's decisions within that ruling, and the owner may overturn any of them.

> **In short.** Most of the avoidable cost is in shared test setup, so make that setup cheaper for every caller while it stays real. Then move only the test cases that assert no Git, SQLite or process behavior.

**Why it matters.** The drain package's tests dominate the `go-test-tillr-drain` check, which has a budget of `4500000` CPU ms in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json). Several tests that look like pure state checks also compare real commit ids, so converting whole tests by name would quietly remove coverage.

**Cost.** Few of the ten slowest tests can move in full. The reduction may fall short of 15-30 CPU-minutes, and the build must then report the gap.

**Start at [Section 2](#2-which-assertions-stay-real)**, which decides what may move.

**Needs your ruling:** None.

**Reads with:** [Load-invariant test budgets](../reference/load-invariant-test-budgets-and-slowness-profiling.md) (where recorded CPU figures come from) and [Drain subpackages and parallel tests](./drain-subpackages-and-parallel-tests.md) (how top-level test names are kept).

---

## 1. What the tests cost today

Original evidence was read at `0842e8647f35` on 2026-12-25 and refreshed at `902b1c6c96c9` on 2026-12-27.

### 1.1 Size and recorded time

- **Package size.** At `902b1c6c96c9`, `tools/tillr-drain/drain/` holds `1,037` direct `*_test.go` files and `4,390` distinct top-level `func Test` declarations (up from `1,008` files and `4,244` `^func Test` lines at `0842e8647f35`).
- **Recorded time.** The drain map in [`tools/go-test-durations.json`](../../tools/go-test-durations.json) has `1,840` entries totaling `3,690.47` seconds. That is elapsed time, not CPU time, and it covers fewer tests than the package now has.
- **Stale entries.** At `902b1c6c96c9`, `266` of the `1,840` drain entries have no matching top-level `func Test` declaration in direct `tools/tillr-drain/drain/*_test.go` files, including `TestDefaultWaitReportsFiveHoldsOnceAcrossOneHundredIdlePasses`. Its live counterpart is `TestDefaultWaitReportsFiveHoldsOnceAcrossTenIdlePasses` in [`idle_test.go`](../../tools/tillr-drain/drain/idle_test.go). Absent entries survive because recording new timings merges them into the map without removing absent tests ([`cli.go`](../../tools/tillr-gate/shards/cli.go)).
- **Pack mirror.** Every direct drain test file under `tools/tillr-drain/drain/*_test.go` is mirrored under `yolo-packs/tillr/files/local/share/tillr/tillr-drain/drain/*_test.go` and verified by the whole-tree `pack-sync` check ([`pack-sync.json`](../../tools/gate/checks/pack-sync.json)). Any edit to a drain test file must sync its pack mirror before commit.

### 1.2 Setup that is already shared

Two fixture builders already copy a repository template that is built once per test process, so replacing them would save little:

- `newRefusalLoopFixtureWithLanes` in [`stage_refusal_test.go`](../../tools/tillr-drain/drain/stage_refusal_test.go), which also copies the SQLite store and writes worktree metadata without running Git.
- `newLoopFixture` in [`loop_test.go`](../../tools/tillr-drain/drain/loop_test.go).

### 1.3 Setup that still repeats

| Source | Repeated work |
| :--- | :--- |
| `workflowLoopFixtureSetup` in [`workflow_loop_test.go`](../../tools/tillr-drain/drain/workflow_loop_test.go) | Runs `git add` and `git commit` on every call, then attaches the production stager, `LaneStager`. |
| `workflowSteps` in the same file | Runs Git for each simulated worker commit and each simulated landing. |
| `commentFixture` in [`comments_test.go`](../../tools/tillr-drain/drain/comments_test.go) | Runs two Git setup commands, attaches `LaneStager`, and starts a shell to print the question index. |

---

## 2. Which assertions stay real

A **boundary assertion** *(coined here)* is one whose result depends on a real Git object, a real child process, or SQLite behavior on disk. Checking a run count, an outcome, an event or a hold reason is not a boundary assertion, even when the test's setup uses Git.

The rule applies to each test case (a subtest, or a whole test without subtests), not to a test name:

1. **A case with any boundary assertion stays real.** Commit ids, refs, `HEAD`, diffs, landings and exit handling all count.
2. **A case that checks rendered brief text may move only if its fixture calls the production brief renderer.** Otherwise the case would check text the fixture wrote itself.
3. **A case whose simulated worker reads a staged file may move only if production code still produces that file.**
4. **When a case's class is unclear, it stays real.**

### 2.1 The ten named tests

| Named test | Decision | Reason |
| :--- | :--- | :--- |
| `TestCommandWorkflowOutcomesAndPreservation` | Keep real | Runs real commands, a shell script and Git. |
| `TestFixerGateJudgesOwnDiffThenNamedChecksAndLands` | Keep real | Builds and runs real binaries. |
| `TestVerifyMissingVerdictReturnsToVerify` | Keep all 4 cases real | Each compares real candidate commit ids and lands. |
| `TestNamedOutputsProducerBindingAndValidation` | Keep `valid` real; 7 refusal cases may move | `valid` checks a real diff, the gate's base commit and a landing. |
| `TestAcquittedTreeItemReturnsOnlyAfterItsFixerLands` | Keep real | Runs real detached gates. |
| `TestJudgeFailingDispositions` | Keep all 14 cases real | Every case checks that trunk `HEAD` did not move. |
| `TestAutomaticCommentsOff` | Move | Checks only that nothing was dispatched, no HTTP request was made and no desk directory exists. |
| `TestDefaultWaitReportsFiveHoldsOnceAcrossOneHundredIdlePasses` | Remove the stale timing entry | The test no longer exists under this name. |
| `TestJudgeRouteBeforeGate` | Keep 4 cases real; 6 may move | `pass`, `preflight`, `dirty` and `commit` compare real commits or refs. |
| `TestProposalLoopOrderCompletedOutputsAndRestart` | Keep 3 cases real; `not allowed` moves | `accepted`, `none` and `refused` reach the gate's base check and a landing. |

### 2.2 The complete list of cases that may move

**Move these three:**

- `TestAutomaticCommentsOff`
- `TestProposalLoopOrderCompletedOutputsAndRestart`, case `not allowed`
- `TestJudgeRouteBeforeGate`, case `mechanical`

**Move these twelve only if the fixture uses the production brief renderer:**

- `TestJudgeRouteBeforeGate`, cases `not-done`, `missing`, `invalid`, `gate-fail` and `land-fail`
- `TestNamedOutputsProducerBindingAndValidation`, the missing, invalid, duplicate, nested-duplicate, trailing, directory and symlink refusals

No other case moves in this work. A case found by profiling is reported as follow-up, with its assertions listed.

---

## 3. What must not change

1. **Test selection and budgets.** Leave affected-test selection, `config/tillr/gate-policy.json` and the shared Go cache settings alone. [`D-GR54`](../reference/gate/decisions-go-tests.md#D-GR54) already defers the drain package from the pre-merge run to the after-merge `go-test-tillr-drain` check.
2. **Test names and assertions.** Three decisions apply:
   - [`D-DPT5`](./drain-subpackages-and-parallel-tests.md#7-decision-ledger) covers top-level test names only: do not rename or delete them.
   - [`R-DFD1`](#R-DFD1) requires assertion parity and current selector coverage.
   - [`D-DFD2`](#D-DFD2) adds that every subtest stays too.
3. **Test execution.** Add no `testing.Short()` skip and no sleep, and keep existing `t.Parallel()` calls.
4. **Architecture limits.** Keep `maxLoopFields = 148`, `maxLoopMutexes = 22` and the `drainAllowlist` in [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go) as they are. Fixture code belongs in `*_test.go` files.
5. **The store.** Keep using copied real SQLite stores. Do not add a fake database.
6. **Production behavior.** Add no test-only mode to production code.

> [!WARNING]
> A passing `CheckDrainTestParity` does not prove item 2. It compares top-level names only when a drain test file was deleted or renamed, and it never looks at subtests or assertions ([`parity.go`](../../tools/tillr-gate/goaffected/parity.go)). This work edits files in place, so the build must compare the names and assertions itself.

---

## 4. Cheaper setup and comparable measurements

### 4.1 Make shared setup cheaper for every caller

These changes affect no assertion, so tests that stay real benefit too:

- **Workflow fixture.** When a caller adds no files of its own, copy a template repository that already contains the workflow commit. Callers that add files keep their own commit. Copy every extra file tracked by the template's Git index (`config/tillr/workflows/scout-then-build@v1.json`, `briefs/item-a.md`) into each lane worktree alongside `base.txt` and `config/tillr/workflows/single-worker@v1.json`, so lane worktrees match their copied index.
- **Comment fixture.** Copy a template that already contains the example document's commit (`docs/design/example.md` and `.gitignore`), copying those tracked files into each lane worktree too.
- **Question index.** Start no shell unless the test is about the question command. In [`comments_test.go`](../../tools/tillr-drain/drain/comments_test.go), remove the shell stub from both `commentFixture` and the recreated loop in `TestCommentPathTwice`. Leaving `LoopConfig.QuestionsCmd` empty starts no subprocess: `SavedVantageQuestions.ensure` ([`questions.go`](../../tools/tillr-drain/internal/docintake/questions.go)), `(*Loop).readAndSaveIndex` ([`loop.go`](../../tools/tillr-drain/drain/loop.go)) and `item.PreloadDesignLanding` via `readDesignIndex` ([`sync_design.go`](../../tools/tillr-item/item/sync_design.go)) all read the fixture tree in-process with `docquestions.ReadTree` (note that the doc comment on `LoopConfig.QuestionsCmd` still mentions `DefaultIndexCommand`, which is stale relative to those branches). For any caller that needs a fabricated index different from the tree, save the index first with `SaveQuestionsIndex` using the same root, commit and command identity (`vantage.IndexCommandName`) that the loop will look up. When testing `commentFixture` edits, target its callers directly: at `902b1c6c96c9`, `33` top-level tests call `commentFixture` directly (plus `4` via `newInFlightFixture`), and only `15` of those match `-run Comment`, while `-run Comment` matches `37` tests including `22` that do not call `commentFixture`.

Each template is built once per test process and never modified. Every test gets its own copy, so parallel tests share no writable state. If building a template fails, every test that needs it fails with that error. When a derived template depends on `getRefusalTemplate(t)`, call `getRefusalTemplate(t)` *before* entering the derived template's `sync.Once` (`once.Do`) so a base-template failure cannot abort the first test without recording the derived template's error.

> [!WARNING]
> `LoopConfig.QuestionsIndex` does not replace `QuestionsCmd`. Its own comment says it overrides the shadow watcher's saved index path and does not replace the question cache used by a loop pass.

### 4.2 Give moved cases a lightweight stager

A **lightweight stager** *(coined here)* is a test fixture that writes the run files a case needs without starting Git. It is not a second brief renderer.

- It writes the session, base-commit and fence files the loop reads, and creates the artifacts directory.
- When a brief is needed, it calls the same renderer as `LaneStager`. Package `drain` already bridges `renderBrief` and `renderBriefWithEnding` in [`stager_bridge.go`](../../tools/tillr-drain/drain/stager_bridge.go) (wrapping `stager.RenderBrief` and `stager.RenderBriefWithEnding` in [`internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go)), while `(*LaneStager).Stage` in [`stage.go`](../../tools/tillr-drain/drain/stage.go) still mixes Git work with `BriefValues` assembly and post-render brief transformations. The build may extract the value assembly and post-render pipeline into a function in the same package without changing its output.
- If that extraction would change production behavior, the twelve conditional cases stay real and the build reports why.
- The `not-done` case also reads settings from `LaneStager` through the type assertion `l.cfg.Stage.(*LaneStager).Template` in [`judge_route_test.go`](../../tools/tillr-drain/drain/judge_route_test.go). Its fixture must supply those settings another way, or the case stays real.

`itemContentStager` in `stage_refusal_test.go` is a useful starting point for the run files, but it writes no `brief.md`.

Moved cases still use a copied real repository, because the loop itself reads Git. They lose only the processes started by the fixture. This work adds no fake Git runner to `LoopConfig`: `Loop.git` also enforces worktree and ref guards, and a fake would bypass them. If profiling shows those calls dominate, the build reports that as follow-up.

### 4.3 Measure targeted tests inside the build run

Measure before editing any fixture, then repeat the same commands afterward. Cover these eight fixture families using anchored `-run` selectors so a family measurement never expands to dozens of unrelated tests (for example, an unanchored `-run Idle` matches `82` tests at `902b1c6c96c9`, and `-run Comment` matches `37`):

| Fixture family | Anchored `-run` selector |
| :--- | :--- |
| Workflow | `^TestNamedOutputsProducerBindingAndValidation$\|^TestProposalLoopOrderCompletedOutputsAndRestart$` |
| Judge route | `^TestJudgeFailingDispositions$\|^TestJudgeRouteBeforeGate$` |
| Planned verification | `^TestVerifyMissingVerdictReturnsToVerify$` |
| Comments | `^TestAutomaticCommentsOff$` |
| Idle passes | `^TestDefaultWaitReportsFiveHoldsOnceAcrossTenIdlePasses$` |
| Loop with sibling binaries | `^TestAcquittedTreeItemReturnsOnlyAfterItsFixerLands$` |
| Command nodes | `^TestCommandWorkflowOutcomesAndPreservation$` |
| Fixer gate | `^TestFixerGateJudgesOwnDiffThenNamedChecksAndLands$` |

For each family, record the exact command and these figures:

- **CPU:** user plus system time for the test process and its children. Go reports elapsed time per test, not CPU time, so measure each family in its own `go test -count=1 -timeout 3m -run '<selector>'` process (using the precompiled test binary with `-test.count=1 -test.timeout=3m -test.run='<selector>'`).
- **Elapsed time.**
- **Process count:** taken in a separate run, so tracing does not inflate the CPU figure.
- **Wait time:** measured directly, for example with Go's block profile or `strace -f -c -w`.

Compile the test binary before timing, so compilation is excluded from both sides. Use the same selectors, flags, host and CPU accounting before and after. Always pass `-timeout 3m` per family so a pre-existing hang cannot consume ten minutes of the 2700s build budget. If a tool is unavailable, name the missing figure instead of estimating it.

**Pre-existing base failures or timeouts.** At `902b1c6c96c9`, commit `81b51df4` changed `(*Loop).waitForTrigger` in [`trigger.go`](../../tools/tillr-drain/drain/trigger.go) to rearm the fallback timer whenever `idleTriggerUnchanged` holds. Because `TestDefaultWaitReportsFiveHoldsOnceAcrossTenIdlePasses` in [`idle_test.go`](../../tools/tillr-drain/drain/idle_test.go) calls `l.pass(context.Background(), &result)` synchronously with `ExitWhenDrained = false`, `StorePollInterval = time.Millisecond`, no `triggerTimer`, no context deadline and no external mutator, `captureIdleState` succeeds and `waitForTrigger` never returns. Do **not** modify `trigger.go`, `idle.go` or `idle_test.go` in this item: `passFixture` already copies the refusal template and fixing unrelated trunk regressions is outside this request's scope.

When any untouched Section 4.3 family fails or hits `-timeout 3m` on the untouched base commit before fixture edits, record its exact command, base commit SHA and failure or timeout output once, omit it from the before/after delta, and report it as a pre-existing trunk failure rather than retrying it or blocking the build. When a family exercised by an edited fixture (such as `Planned verification` via `workflowLoopFixtureSetup`) already fails at the untouched base commit, record the base failure alongside the after result so the report separates pre-existing trunk failures from candidate regressions; raise `OBSTACLE: trunk` only if a base failure prevents verifying the candidate's own changes.

> [!WARNING]
> Never calculate wait as elapsed time minus CPU time. Parallel tests can use more CPU time than elapsed time, which makes the result negative. Plain `strace -c` reports system CPU time, not waiting; `-w` selects elapsed time.

### 4.4 Compare the whole suite outside the build run

The build run does not execute the full suite. The comparison needs two **cold runs** *(coined here)*: whole-suite runs in which every test executed and no earlier result was reused. The Go build cache may be warm.

A recorded trunk run is not automatically cold. The `go-test-tillr-drain` check passes `--cache` and `--shared-verdicts`, so it can reuse results ([`go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json)). A recorded run counts only if both of these hold:

- Its timing record says the check `ran` and names a CPU source. `tillr-trace slow --check go-test-tillr-drain` reads these records.
- Its cache summary line reports `groups cached 0` and no unknown or not-started packages.

The comparison has two steps:

1. **Before:** the build report names its base commit. Before the change lands, the drain operator identifies a cold run at that commit or records one.
2. **After:** the drain operator does the same for the landed commit and compares the two.

When no recorded run qualifies, the operator runs the same shard command without result reuse and records user plus system CPU for the whole process tree. Both sides must use the same host, options and CPU accounting, so a recorded run is never compared with a separately run one.

The 15-30 CPU-minute reduction is the target for this comparison. A smaller reduction is reported as measured and does not justify removing coverage.

---

## 5. Build order and completion

1. **Measure** the eight families ([Section 4.3](#43-measure-targeted-tests-inside-the-build-run)) with anchored `-run` selectors and `-timeout 3m`, and name the base commit for the whole-suite comparison. Record any pre-existing base failure or timeout once and move on.
2. **Change the shared setup** ([Section 4.1](#41-make-shared-setup-cheaper-for-every-caller)).
3. **Move the three unconditional cases**, then the twelve conditional cases if the renderer condition holds ([Section 2.2](#22-the-complete-list-of-cases-that-may-move)).
4. **Measure again** with the same commands for every passing family.
5. **Sync the pack mirror.** Run `just pack-sync` (`.justfile` recipe calling `go run -C tools/tillr ./cmd/pack-mirror --sync .`) so every edited file under `tools/tillr-drain/drain/` matches its mirror under `yolo-packs/tillr/files/local/share/tillr/tillr-drain/drain/`, and confirm with `go run -C tools/tillr ./cmd/pack-sync-check`.
6. **Update the timing file last.** Refresh the entries for the passing tests that were measured again; never overwrite an entry with a timed-out or pre-existing-failure measurement. Remove **every** drain entry whose top-level test is absent from direct `tools/tillr-drain/drain/*_test.go` files (`266` entries at `902b1c6c96c9`, including the 100-pass entry).

The build is complete when:

- The report gives before and after figures (and the exact commands) for every passing Section 4.3 family, including any that did not improve, and records the base commit SHA and failure or timeout output for any untouched family that already failed or timed out at the base commit.
- Every moved case is listed with its assertions, and each assertion still exists; any unmoved conditional case states why the production renderer condition did not hold.
- Every top-level test and subtest present at the base commit is still present.
- Targeted `-race` runs covering the affected fixture callers and moved cases pass, `TestArchitecture` passes, and `go run -C tools/tillr ./cmd/pack-sync-check` passes.
- The timing file has fresh entries for the passing measured tests and no entry for any absent drain test.
- The report names the base commit for the whole-suite comparison, and lists remaining heavy fixture families as follow-up. The drain operator reports the whole-suite result and any gap to the target.

If time runs short, a finished shared-setup change (with pack mirror synced, before/after measurements reported, and timing file refreshed and pruned) is a valid stopping point. The build then lists each case that has not moved and states the renderer decision for the twelve conditional cases.

---

## 6. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="R-DFD1"></a>`R-DFD1` | **Owner ruling (verbatim):** "Owner ruling: retain real Git/SQLite/process boundary contract assertions and current selector coverage; migrate only enumerated pure state-transition assertions with assertion parity; record a same-environment cold CPU baseline before conversion and compare after (outside lane timeout)." | 2026-12-23, owner | Sets what stays real, what may move and where the whole-suite comparison happens. |
| <a id="D-DFD1"></a>`D-DFD1` | **Designer's decision; the owner may overturn it.** Classify by test case and assertion, and move only the cases in [Section 2.2](#22-the-complete-list-of-cases-that-may-move). **Rejected:** classifying whole tests by name. | 2026-12-25, designer | Tests that look like state checks also assert real commits, refs and diffs. |
| <a id="D-DFD2"></a>`D-DFD2` | **Designer's decision; the owner may overturn it.** Leave test selection, budgets, top-level test and subtest names, parallelism, architecture limits and real SQLite stores unchanged. **Rejected:** short-mode skips and a fake database. | 2026-12-25, designer | The saving must come from cheaper setup, not from less checking. |
| <a id="D-DFD3"></a>`D-DFD3` | **Designer's decision; the owner may overturn it.** Measure eight fixture families inside the build run with anchored `-run` selectors and `-timeout 3m`, record any untouched pre-existing base failure or timeout once instead of retrying or fixing unrelated code, and compare two cold whole-suite runs outside the build run. **Rejected:** two full suites in one build run, unanchored or unbounded family runs, trunk runs that reused cached results, and wait calculated from CPU time. | 2026-12-25 (refined 2026-12-27), designer | Follows [`R-DFD1`](#R-DFD1), keeps before and after figures comparable, and prevents a broken untouched trunk test (such as `TestDefaultWaitReportsFiveHoldsOnceAcrossTenIdlePasses` after `81b51df4`) from burning the 2700s build budget. |
| <a id="D-DFD4"></a>`D-DFD4` | **Designer's decision; the owner may overturn it.** Use committed templates (resolving `getRefusalTemplate` before derived `sync.Once` and copying all tracked files into lane worktrees), question input without a shell, and a lightweight stager that calls the production renderer. **Rejected:** `LoopConfig.QuestionsIndex` as a replacement for `QuestionsCmd`, and a fake Git runner. | 2026-12-25 (refined 2026-12-27), designer | The first rejected option does not feed loop passes, and the second would bypass Git guards. |
| <a id="D-DFD5"></a>`D-DFD5` | **Designer's decision; the owner may overturn it.** Build in this order: measure, shared setup, named cases, measure again, `pack-sync`, timing file (pruning all absent drain entries). **Rejected:** rewriting fixtures across the package before measuring. | 2026-12-25 (refined 2026-12-27), designer | Shared setup helps the most callers, keeps pack mirrors green, and leaves a safe stopping point. |
