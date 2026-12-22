---
title: "Drain suite trunk recovery - keeping the drain test suite hermetic, lock-safe, and diagnosable"
status: accepted
stage: CURRENT
verified: 2026-12-01
verified_commit: 60b476c487c91764590354b50bcec0e65823ff93
covers:
  - tools/tillr-drain/drain/
  - tools/tillr-drain/heavyrun/
  - tools/tillr-drain/internal/docintake/
  - tools/tillr-drain/internal/procguard/
  - tools/tillr-gate/shards/
  - tools/tillr/siblings/
  - tools/tillr/store/ioguard.go
tags: [tillr, drain, gate, testing, recovery, reference]
summary: "How the tools/tillr-drain test suite stays hermetic, free of SQLite write-lock I/O, and aligned with current loop contracts, and how trunk-proof sharding, per-test pinning, and fixer linking behave when the suite runs under load."
---

# Drain suite trunk recovery - keeping the drain test suite hermetic, lock-safe, and diagnosable

**Status:** Verified 2026-12-01 against `60b476c487c91764590354b50bcec0e65823ff93`.

The `tools/tillr-drain` test suite exercises live drain loops, Git worktrees, SQLite store transactions, and namespace-confined worker runs. This reference documents the invariants that keep those tests independent of shard ordering, scrubbed CI environments, and SQLite write-lock contention, together with the trunk-proof mechanisms that diagnose failures without bulk-disabling tests or raising timeouts.

| Component | Lives in |
| :--- | :--- |
| Drain suite CLI binary bundle and test helpers | [`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/) (`ensureDrainBinDir`, `drainBinDir`) |
| Sibling binary bundle resolution | [`tools/tillr/siblings`](../../tools/tillr/siblings/) (`Resolve`, `hasOtherPlainTillr`) |
| SQLite write-lock I/O guard | [`tools/tillr/store/ioguard.go`](../../tools/tillr/store/ioguard.go) (`CheckIO`, `ErrIOUnderWrite`) |
| Synchronous cold question-index loading | [`tools/tillr-drain/internal/docintake`](../../tools/tillr-drain/internal/docintake/) (`NewSavedQuestionsInitialSync`, `ErrNoIndexYet`) |
| Heavy trunk proof and attribution | [`tools/tillr-drain/heavyrun`](../../tools/tillr-drain/heavyrun/) (`HeavyRunner`; tip-scoped verdicts, no historical attribution) |
| Heavy proof fixer filing and open-item linking | [`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/) (`fixHeavyChecks`, `findOpenCheckFixer`, `linkMatchingOpenFixers`) |
| Heavy-suite process priority | [`tools/tillr-drain/internal/procguard`](../../tools/tillr-drain/internal/procguard/) (`ProcessPriority.ApplyHeavyToCmd`) |
| Sharded test runner and hermetic environment | [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/) (`applyHermeticEnv`, `failureFold`, `DisabledFailures`, `CheckWholeSuiteWorkerRefusal`) |

**Reads with:** [Landing principles](../design/landing-principles.md) (durable rulings, including [Principle 11](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)), [gate reference](./gate.md), [store contention](./tillr-store-contention.md), and [trunk-repair builder obstacles](../design/trunk-repair-builder-obstacles.md).

---

## 1. Principles and invariants

Three invariants govern how `tools/tillr-drain` tests and trunk proofs handle failures:

1. **Diagnose failures instead of hiding or waiting them out.** Never bulk-disable failing `tillr-drain` tests in [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json), bulk-retire live contract tests in [`tools/tillr-drain/retired-tests.json`](../../tools/tillr-drain/retired-tests.json), or raise shard timeouts and hang guards to mask stalls ([Landing Principle 11](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)).
2. **Keep Git and filesystem I/O outside `store.WriteTx`.** Any operation that spawns `git` or reads worktree files while holding the SQLite write lock fails `store.CheckIO` (`ErrIOUnderWrite` in [`tools/tillr/store/ioguard.go`](../../tools/tillr/store/ioguard.go)). State transitions read or claim state, perform Git or filesystem work outside the transaction, and commit in a short `WriteTx`.
3. **Hermetic tests must not depend on shard execution order or host environment.** Every test binary directory that contains more than one `tillr*` binary must provide a complete sibling bundle, and tests running under `tillr-gate shards` must supply any adapter directories or flags they need rather than reading host `PI_*` or `TILLR_*` variables.

---

## 2. Hermetic test environment and sibling bundles

### Complete sibling binary bundles

When a directory holds `tillr-drain` and at least one other plain `tillr*` binary, `siblings.Resolve` (`hasOtherPlainTillr` in [`tools/tillr/siblings`](../../tools/tillr/siblings/)) classifies that directory as a distribution bundle and refuses `PATH` fallback for missing siblings. A partial bundle therefore fails subprocess calls with exit status 2, stalls live-loop tests waiting on child marker files, and makes earlier-vs-later tests in the same shard depend on execution order.

To prevent partial bundles, `ensureDrainBinDir` in [`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/) compiles the complete seven-binary bundle (`tillr-drain`, `tillr-gate`, `tillr-land`, `tillr-run`, `tillr-item`, `tillr-store`, `tillr`) into the shared test binary directory once per test process.

### Hermetic shard environment and subprocess fixtures

`tillr-gate shards` runs every test under `applyHermeticEnv` ([`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/)), which isolates `TMPDIR`, `HOME`, `XDG_CONFIG_HOME`, and `GIT_CONFIG_GLOBAL`, sets `GIT_CONFIG_NOSYSTEM=1` and `GOFLAGS=-mod=readonly`, and scrubs `TILLR_*` and `PI_*` variables. Tests that invoke `run-pi` or `preflight_brief` stage their own isolated `PI_CODING_AGENT_DIR` and per-lane `brace-literals` / `base_sha` files.

`tillr-drain loop` defaults `--classify-unanchored` to `true`, which expands unanchored `single-worker@v1` items into a two-stage `classify` then `work` workflow. Subprocess tests that exercise single-worker fixtures pass `--classify-unanchored=false` explicitly rather than altering the production CLI default.

> [!WARNING]
> Do not call `tillr-gate shards` directly from inside a worker lane. `CheckWholeSuiteWorkerRefusal` ([`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/)) refuses ungranted worker calls to `tillr-gate shards` on repository modules so parallel lanes cannot saturate host CPUs.

---

## 3. Lock-safe state transitions and cold index reads

### Moving Git and file I/O out of `store.WriteTx`

`store.CheckIO` ([`tools/tillr/store/ioguard.go`](../../tools/tillr/store/ioguard.go)) rejects subprocess and filesystem I/O inside `store.WriteTx`. Held-lane resets (`held_lane.go`), held-fork resets (`held_fork.go`), retry-supersede resets (`retry_supersede.go`), unfinished-run cleanups (`end_unfinished_runs.go`), examination and set-aside recovery (`recovery.go`, `refs.go`, `workflow_exit.go`), and fork-drift/gate-failure classification (`fork_drift.go`, `settle_judge.go`) all pre-read definition bodies (`briefs/<id>.md`), `git status --porcelain`, and `git rev-parse` targets before opening `store.WriteTx`.

In [`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/), `settleActorsBeforeDrained` checks `hasActionableEventsSince` rather than treating every appended event as forward progress. Repeated non-actionable `drain.lane-kept` records therefore do not cause an infinite GC barrier loop when an item rests in a terminal hold.

### Synchronous initial question-index load on cold stores

When `.tillr/state.db` already holds a saved questions index, the drain refreshes it off the pass goroutine. When no saved index exists yet and no background refresh is in flight, `NewSavedQuestionsInitialSync` (`allowInitialSync` in [`tools/tillr-drain/internal/docintake`](../../tools/tillr-drain/internal/docintake/)) performs a synchronous initial index read so cold `Plan`, `pass`, `planFace`, and `whyFace` calls do not fail with `ErrNoIndexYet`.

---

## 4. Trunk proof behavior, pinning, and fixer linking

### Cross-check fanout and shard timeouts

During a post-merge trunk proof, `HeavyRunner` ([`tools/tillr-drain/heavyrun`](../../tools/tillr-drain/heavyrun/)) invokes `tillr-gate --heavy-tree`, and `runPlanChecks` ([`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go)) launches every selected heavy check concurrently. Within each module suite, `runCachedShards` ([`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/)) caps concurrent shards at `MaxShards`, while `ProcessPriority.ApplyHeavyToCmd` ([`tools/tillr-drain/internal/procguard`](../../tools/tillr-drain/internal/procguard/)) lowers heavy-proof child priority relative to worker lanes. When a shard contains a hung test or severe CPU contention, exceeding `DefaultShardTimeout` aborts the shard and leaves its remaining tests unexecuted.

### Unpinned shard folding

`failureFold` ([`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/)) aggregates shard outcomes by Go package. When any shard of a package exits non-zero without pinning a concrete leaf test name (for example, on a shard timeout), `failureFold` discards `DisabledFailures` for that entire package and fails the package check.

### Heavy-proof attribution, tip fixers, and open-item linking

`HeavyRunner.Run` ([`tools/tillr-drain/heavyrun`](../../tools/tillr-drain/heavyrun/)) judges the trunk tip directly (`judgeTip`) rather than running automatic culprit bisection and automatic trunk reverts on every proof. When a heavy check fails, `fixHeavyChecks` ([`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/)) attaches `mechanicjob.LandingsNote` and calls `linkMatchingOpenFixers` (`findOpenCheckFixer`) to avoid filing duplicate trunk fixers when an actionable open item already covers the failing check. A red verdict is recorded once, at the tested tip, with the failing check identity and its logs. The proof probes no historical commit: `FindFirstRed` and `SearchFirstRed` no longer exist, and no proof-time path reverts a landing or rewrites `heavy-attributions.json`. Existing `heavy-attributions.json` files are read-only compatibility state read by `ReadHeavyAttributions`. The only remaining revert-side entry point is `withdrawRevertedVerdicts`.

---

## 5. Additional suite-contract invariants

Four additional invariants keep `tools/tillr-drain` aligned with current runtime behavior:

- **Non-landing startup:** `ensureAuthorityDirs` ([`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/)) short-circuits when `l.nonLanding` is true so hook, command-only, and non-Git loops never invoke `git rev-parse`.
- **Trunk-acquitted candidate re-gating:** `candidateCommitAvailable` and `resolveElsewhere` ([`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/)) verify that an acquitted candidate's commit pin ref still exists before reusing a kept lane worktree, avoid re-gating while a blocking `fixer-main-*` remains unresolved, and preserve `RebasedFromHead` in `resolves_via` when a rebase drops an already-landed commit.
- **Namespace confinement and lease reaping:** `tillr-run` confines worker runs in private PID and mount namespaces with `.git/refs` read-only to the child, and orphan-lease reaping clears unbounded leases whose runs have ended; tests that simulate out-of-band ref writes perform them from the test harness rather than from inside the confined worker.
- **Indexed plan history and workflow guards:** `applyPlanRecorded` ([`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/)) ignores stale claims after concurrent `dispatchStartedKind` writes, and `judge` verifies that a staged `verify` worktree tip matches `Candidate.HeadSHA`.

---

## 6. Current values

| Parameter or path | Value | Defined in | Purpose |
| :--- | :--- | :--- | :--- |
| `DefaultShardTimeout` | `480.0` seconds | [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go) | Per-shard wall-clock deadline before `tillr-gate shards` aborts a shard |
| `MaxShards` | `2 * runtime.NumCPU()` (minimum `12`) | [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go), [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) | Maximum concurrent shards per Go module suite |
| `ErrNoIndexYet` | `"no question index has been read yet"` | [`tools/tillr-drain/internal/docintake/questions.go`](../../tools/tillr-drain/internal/docintake/questions.go) | Error returned when an uninitialized `SavedVantageQuestions` cannot read synchronously |
| `ErrIOUnderWrite` | Refusal error | [`tools/tillr/store/ioguard.go`](../../tools/tillr/store/ioguard.go) | Error returned by `store.CheckIO` when Git or file I/O runs inside `store.WriteTx` |
| Disabled tests list | [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) | Repository gate config | Per-test disable list; holds zero `tillr-drain` tests at verification commit |
| Retired tests list | [`tools/tillr-drain/retired-tests.json`](../../tools/tillr-drain/retired-tests.json) | Drain module config | Retired drain test list; holds zero `tillr-drain` tests at verification commit |

---

## Why it's this way

These rulings from the `2026-11-30`–`2026-12-01` trunk-recovery investigation remain binding on future changes to `tools/tillr-drain` and its test suite:

| ID | Ruling |
| :--- | :--- |
| <a id="O-DSR1"></a>O-DSR1 | Record both under-load trunk-proof failures and idle uncached per-test measurements separately; never file recovery work into the Icebox or rely on ad-hoc operator store scripts. |
| <a id="O-DSR2"></a>O-DSR2 | Always record host 1-minute load average alongside suite measurements when express or host activity is present rather than treating host load alone as a suite obstacle. |
| <a id="D-DSR1"></a>D-DSR1 | Keep the full seven-binary sibling bundle in `drainBinDir` and stage isolated `PI_CODING_AGENT_DIR` / `--classify-unanchored=false` in single-worker CLI subprocess tests without weakening the production `--classify-unanchored=true` default or disabling tests. |
| <a id="D-DSR2"></a>D-DSR2 | Perform a synchronous initial question-index read when `.tillr/state.db` has no saved index yet while keeping background refresh once a saved index exists. |
| <a id="D-DSR3"></a>D-DSR3 | Split held-lane, held-fork, retry-supersede, and unfinished-run resets so Git/worktree I/O runs outside `store.WriteTx`, and prevent non-actionable `drain.lane-kept` events from spinning `settleActorsBeforeDrained`. |
| <a id="D-DSR4"></a>D-DSR4 | Pre-read `briefs/<id>.md`, `git status --porcelain`, and `git rev-parse` targets outside `store.WriteTx` in recovery, set-aside, and fork-drift paths. |
| <a id="D-DSR5"></a>D-DSR5 | Test `withdrawRevertedVerdicts` directly while asserting `HeavyRunner.Run` tip-judging, that a red proof files one check-scoped fixer at the tested tip without probing history (`TestRedHeavyProofFilesCheckScopedFixerAtTestedTipWithoutProbingHistory`), and that an existing `heavy-attributions.json` stays byte-identical (`TestHeavyProofLeavesExistingAttributionsFileUnchanged`), without bulk-retiring heavy tests. |
| <a id="D-DSR6"></a>D-DSR6 | Short-circuit `ensureAuthorityDirs` on non-landing loops and preserve running settings across degraded unknown-table `.tillr.toml` landings. |
| <a id="D-DSR7"></a>D-DSR7 | Avoid re-gating trunk-acquitted candidates while their blocking `fixer-main-*` is open, redo candidates whose commit pin ref is gone, and preserve `RebasedFromHead` in `resolves_via`. |
| <a id="D-DSR8"></a>D-DSR8 | Perform out-of-band ref writes from the test harness rather than inside `tillr-run`-confined workers, and give synthetic lease tests live lease holders. |
| <a id="D-DSR9"></a>D-DSR9 | Keep `judge`'s verify lane-tip guard, restart conflict-fix continuation, and pinned evaluator narrowing aligned across workflow tests and production code. |
| <a id="D-DSR10"></a>D-DSR10 | Reject stale plan claims across concurrent `dispatchStartedKind` writes, reap dead sibling claims on restart, and keep `why` and `Plan` decision payloads consistent. |
