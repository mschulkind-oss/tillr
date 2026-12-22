---
title: "Sub-package boundaries and native t.Parallel() test isolation for tools/tillr-drain/drain"
status: accepted
stage: DECIDED
updated: 2026-12-22
tags:
  - tillr
  - drain
  - architecture
  - testing
  - parallelism
  - design
summary: "Reconciles the historical b7f6fe90 tools/tillr-drain/drain baseline with the implemented E01-E23 package decomposition, records the current 2026-12-22 parallel-test snapshot, and leaves the non-extraction test-isolation tasks in drain-subpackages-and-parallel-tests-plan.md."
next: "Build the remaining test-isolation tasks dpt-s1, dpt-s8c, dpt-s8d, and dpt-s8i in drain-subpackages-and-parallel-tests-plan.md; package extraction E01-E23 is complete, and no question is open."
depends-on:
  - ../reference/tillr-drain-package-decomposition.md
  - ../reference/gate.md
  - landing-principles.md
related:
  - ./drain-subpackages-and-parallel-tests-plan.md
vantage:
  status-chip: true
---

# Sub-package boundaries and native `t.Parallel()` test isolation for `tools/tillr-drain/drain`

**Status:** Decided and planned in [`drain-subpackages-and-parallel-tests-plan.md`](./drain-subpackages-and-parallel-tests-plan.md). Reconciled against `91e69daa` on 2026-12-22: the parent `E01`–`E23` decomposition is complete, including `E19`, `E20`, and `E22`, and `E21` remains superseded. The post-extraction tree has `194` direct non-test `.go` files and `927` direct `*_test.go` files in `tools/tillr-drain/drain/`; `520` test files call `t.Parallel()` (`305` in `drain/`, `215` in `internal/*`), and `56` direct `drain/` test files still call `Setenv`, `Unsetenv`, or `Chdir`. Slices `S1`–`S3` have meaningful landed coverage, and `S8` still owns the remaining per-instance seam and process-global-test work. The current package/file/`Loop` ceilings are the `167` allowlisted core files, `148` `Loop` fields, and `22` mutexes settled by parent [`D-DPD24`](../reference/tillr-drain-package-decomposition.md#D-DPD24), not this document's pre-implementation `45`/`45`/`8` aspiration. Owner rulings [`OQ-DPT1`](#OQ-DPT1), [`OQ-DPT2`](#OQ-DPT2), and [`OQ-DPT3`](#OQ-DPT3) remain settled; every `D-DPT*` entry is a designer's decision that the owner may overturn.

> **In short.** Splitting `tools/tillr-drain/drain` into single-job `internal/*` packages fixes `go-affected` cache invalidation, and separating the `123` process-global (`Setenv`/`Chdir`) files and `15` mutable-global-blocked files from the `544` hermetic test files unlocks native `t.Parallel()` under `go test ./...` without violating [`D-GR47`](../reference/gate.md#D-GR47) or dropping a single test.

**Why it matters.** At `b7f6fe90`, `tools/tillr-drain/drain` compiles `190` production `.go` files (`179` domain + `11` bridge/alias) and `682` `*_test.go` files (`2,622` executable `Test*` functions) into one package with `0` `t.Parallel()` calls, so any edit invalidates the whole `drain.test` binary and forces sequential `-parallel 1` execution behind custom sharding (`tillr-gate shards -k 6`).

**The shape.** Keep the completed `internal/*` extraction map and the parent document's ratcheted coordinator ceilings, then finish the remaining per-instance/global isolation: migrate the `D-DPT8` probe and counter seams, reduce parameterizable process-global test configuration, and leave only genuine `Chdir` / exec / signal cases in Go's Phase 1.

**Cost.** The historical extraction-and-parallelism estimate covered `15` test hooks, `4` `os.Stderr` redirects, `11` extraction commits (with synchronized gate-edge and parity updates), and `544`+ hermetic test files. That extraction work is complete; remaining cost is the `dpt-s1`, `dpt-s8c`, `dpt-s8d`, and `dpt-s8i` seam-injection and process-global-test migrations described in the companion plan.

**Start at [§2](#2-concrete-sub-package-boundaries-and-dependency-direction)** for the sub-package map and layer DAG, and **[§3](#3-process-global-test-isolation-and-native-tparallel-architecture)** for how the `123` process-global files separate cleanly from the `544` hermetic files.

**Needs your ruling:** None - [`OQ-DPT1`](#OQ-DPT1), [`OQ-DPT2`](#OQ-DPT2), [`OQ-DPT3`](#OQ-DPT3), and parent [`OQ-DPD1`](../reference/tillr-drain-package-decomposition.md#OQ-DPD1) are all settled.

**Reads with:** [`drain-subpackages-and-parallel-tests-plan.md`](./drain-subpackages-and-parallel-tests-plan.md) (companion build plan for `dpt-s1` through `dpt-s8d`), [`tillr-drain-package-decomposition.md`](../reference/tillr-drain-package-decomposition.md) (parent `E01`–`E23` extraction reference and [`OQ-DPD1`](../reference/tillr-drain-package-decomposition.md#OQ-DPD1)), [`docs/reference/gate.md`](../reference/gate.md) ([`D-GR47`](../reference/gate.md#D-GR47), [`D-GR54`](../reference/gate.md#D-GR54)), and [`landing-principles.md`](./landing-principles.md).

---

## 1. Measured Baseline at `b7f6fe90` and Reconciliation with the Parent Decomposition

### 1.1 Exact tree measurements at `b7f6fe90`

Measured directly on `b7f6fe90` (`fd`, `rg`, and AST inspection of [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)):

| Metric | Value at `b7f6fe90` | Command / source |
| :--- | ---: | :--- |
| Non-test `.go` files in `drain/` | **`190`** (`179` domain + `11` bridge/alias) | `fd -d 1 -e go --exclude '*_test.go' . tools/tillr-drain/drain \| wc -l` |
| `*_test.go` files in `drain/` | **`682`** | `fd -d 1 '_test\.go$' tools/tillr-drain/drain \| wc -l` |
| Executable `Test*` functions in `drain/` | **`2,622`** (excl. `TestMain`, `TestEdgeInputs`) | `rg -n '^func Test[A-Z0-9]' tools/tillr-drain/drain/*_test.go \| grep -v -E 'func Test(Main\|EdgeInputs)\(' \| wc -l` |
| `t.Parallel()` calls in `drain/` and `internal/` | **`0`** | `rg -l 't\.Parallel\(\)' tools/tillr-drain/drain/ tools/tillr-drain/internal/ \| wc -l` |
| `Setenv`/`Unsetenv`/`Chdir` test files in `drain/` | **`123`** (`119` `Setenv`/`Unsetenv`, `5` `Chdir`, `1` overlap) | `rg -l '\.(Setenv\|Unsetenv\|Chdir)\(' tools/tillr-drain/drain/*_test.go \| wc -l` |
| Non-`Setenv`/`Chdir` test files in `drain/` | **`559`** (`82.0%` of `682`) | `682 - 123` (`15` blocked by package globals, **`544`** immediately parallel-safe) |
| `tools/tillr-drain/internal/` directories | **`41`** (`40` layered packages + `testinputs`) | `fd -d 1 -t d . tools/tillr-drain/internal \| wc -l` |
| `Test*` functions in `internal/*` | **`231`** (`0` `t.Parallel()`) | `rg -n '^func Test[A-Z0-9]' tools/tillr-drain/internal/ \| grep -v -E 'func Test(Main\|EdgeInputs)\(' \| wc -l` |
| `struct Loop` fields / mutexes vs ceiling | **`159 / 159`** fields, **`26 / 26`** mutexes (`100%` full) | `maxLoopFields`, `maxLoopMutexes` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) |

*(The filed request cited `2,605` tests across `678` test files; `4` test files and `17` tests landed on trunk between filing and `b7f6fe90`, while the `123` `Setenv`/`Chdir` count is unchanged.)*

### 1.2 Reconciliation with the parent decomposition

[`tillr-drain-package-decomposition.md`](../reference/tillr-drain-package-decomposition.md) already defines the `E01`–`E23` production decomposition under [`R-DPD1`](../reference/tillr-drain-package-decomposition.md#11-owner-direction-and-standing-rules). By `b7f6fe90`:

- **10 planned extractions have landed:** `E01` (`internal/drainmodel`, `59c72862`), `E02` (`internal/procguard`, `ab7bf375`), `E03` (`internal/boundary`, `e60c543a`), `E04` (`internal/storelog`, `c7c6a8a1`), `E05` (`internal/runhistory`, `a9e77e15`), `E06` (`internal/policy`, `35abb81a`), `E07` (`internal/gatespans`, `2527c9ca`), `E09` (`internal/docintake`, `372b0967`), `E10` (`internal/triage`, `e2f5ebe7`), and `E12` (`internal/lanepool`, `80bd11ff`).
- **1 planned extraction is superseded:** `E21` (`internal/startfast`) was retired in `1827b94d` and replaced by `internal/bgactors` and `internal/stagelaunch` (`345d995c`).
- **30 feature-scoped `internal/*` packages** were added directly under `tools/tillr-drain/internal/` (Layers `0`–`3`) because `TestArchitecture` bans new domain `.go` files in `drain/`.
- **All extraction items are now built:** `E01`–`E20` and `E22` landed, `E21` was superseded, and `E23` aligned `DeferredProofPackages` with [`OQ-DPD1`](../reference/tillr-drain-package-decomposition.md#OQ-DPD1). The implemented structural source of truth is the parent reference document, including [`D-DPD24`](../reference/tillr-drain-package-decomposition.md#D-DPD24); only the test-isolation work in this design's `D-DPT8` / `S8` remains incomplete.

What the parent decomposition did **not** address at `b7f6fe90` was test parallelism: even after `E01`–`E22`, `0` tests called `t.Parallel()` at that baseline, the `123` `Setenv`/`Chdir` files and `15` mutable-global files remained entangled with the `544` hermetic files inside `package drain`, and `tools/tillr-gate/shards` pinned `-p 1 -parallel 1` and `GOMAXPROCS=1`. The implementation has since landed the extraction map, native `t.Parallel()` coverage, sharding relaxation, and test-env lint. At `91e69daa`, `520` test files call `t.Parallel()` and `56` direct `drain/` test files still use process-global test configuration; the remaining work is the `D-DPT8` seam cleanup and `S8` reduction to genuine Phase 1 cases.

### 1.3 Why four coupling hubs still knot `drain`

AST symbol cross-referencing across the `179` domain `.go` files at `b7f6fe90` identified four hubs holding subsystems inside `package drain`:

1. **`struct Loop` (`drain/loop.go`, `159` fields, `26` mutexes):** Over half of `Loop`'s methods never touch mutable coordinator state; they take `(l *Loop)` solely for ambient fields (`l.cfg.Store`, `l.cfg.Root`, `l.cfg.Now`, `l.git`, `l.reportf`).
2. **`Candidate` (originally in `drain/loop.go`; extracted to [`tools/tillr-drain/internal/judgesettle/candidate.go`](../../tools/tillr-drain/internal/judgesettle/candidate.go) in `b4581c72`):** At `b7f6fe90`, `Candidate` was referenced by `88` production files and `142` test files and lived in `drain/loop.go`, so no `internal/*` package could reference it without violating [`D-GR47`](../reference/gate.md#D-GR47). Extraction (`E15`) moved `type Candidate` into `internal/judgesettle/candidate.go` with a type alias (`Candidate = judgesettle.Candidate`) in [`tools/tillr-drain/drain/judgesettle_bridge.go`](../../tools/tillr-drain/drain/judgesettle_bridge.go).
3. **`plan.go` (`5,080` lines):** Mixes `Decision` value types and `Reason*`/`Action*` constants with `Plan(...)` and SQLite read helpers.
4. **`pass.go` (`4,457` lines):** Mixes SQLite pending-work event projection (`pendingWork`, `readPending`, `foldPendingHistory`) with the pass execution driver (`applyPlan`).

---

## 2. Concrete Sub-Package Boundaries and Dependency Direction

### 2.1 Mapping the 179 remaining domain files to concrete sub-packages (`D-DPT1`)

Every one of the `179` non-bridge domain `.go` files in `tools/tillr-drain/drain/` at `b7f6fe90` mapped to one of the `11` `internal/*` targets (`E08`, `E11`, `E13`–`E20`, `E22`) or the `drain` coordinator core. All eleven targets have now landed in `tools/tillr-drain/internal/`. The table records the implemented boundary map; current anti-decay limits follow parent [`D-DPD24`](../reference/tillr-drain-package-decomposition.md#D-DPD24).

| Target package | Layer | Request domain(s) covered | Core responsibilities & representative source files |
| :--- | :---: | :--- | :--- |
| `internal/steps` (`E08`, landed `d9b8dc18`) | `4` | workflow/dispatch, replay/gate | Subprocess step execution, hooks, worker sessions, running agent tracking (`steps.go`, `step_check.go`, `running_agents.go`, `hooks.go`, `hook_completion.go`, `resume.go`, `stop.go`, `worker_session.go`, `adapter_build.go`). |
| `internal/desk` (`E11`, landed `16f42d62`) | `5` | briefs/render | Brief rendering, comment intake/observatory, designer compaction, retry summaries (`node_brief.go`, `node_outputs.go`, `comments.go`, `designer.go`, `designer_compaction.go`, `retry_brief.go`, `design_*.go`; `comment_intake.go` and `comment_observatory.go` are already extracted to `tools/tillr-drain/internal/desk/`). |
| `internal/stager` (`E13`, landed `8f2367ad`) | `6` | lanes/leases, fork staging | Worktree staging, fork checkouts, fork drift/leftover detection, held lanes/forks (`stage.go`, `fork_checkout.go`, `fork_drift.go`, `fork_leftover.go`, `held_fork.go`, `held_lane.go`, `worktree_collect.go`, `lane_copy.go`, `lane_rotation.go`, `ended_item_lane.go`). |
| `internal/flowgraph` (`E14`, landed `33a335f2`) | `7` | workflow/dispatch | Workflow graph evaluation, defaults, exit records, parallel nodes, failover (`workflow.go`, `workflow_defaults.go`, `workflow_evaluator.go`, `workflow_exit.go`, `workflow_exit_record.go`, `workflow_failover.go`, `workflow_order.go`, `parallel.go`, `graph_proposal.go`). |
| `internal/judgesettle` (`E15`, landed `b4581c72`) | `8` | judge/settle, replay/gate | `Candidate` value model (`internal/judgesettle/candidate.go`), judge receipts, settlement claims, gate stall/recovery/conflict, unreadable judge recovery, verify triage (`judge.go`, `judge_landing.go`, `settle_judge.go`, `paused_judge_unreadable.go`, `gate_recovery.go`, `gate_conflict.go`, `gate_stall.go`, `gate_start_error.go`, `worker_gate.go`, `verify_return.go`, `verify_triage.go`). |
| `internal/fixerloop` (`E16`, landed `fb76ff64`) | `8` | fixer, replay/gate | Automated conflict resolution, fixer gate/rebase/resolve/settle/wait, flaky repair (`conflict.go`, `fixer_gate.go`, `fixer_paths.go`, `fixer_rebase.go`, `fixer_resolve.go`, `fixer_settle.go`, `fixer_wait.go`, `flaky_repair.go`). |
| `internal/trunkland` (`E17`, landed `7db85fd4`) | `9` | trunk/proof | Trunk lock, squash landing, branch/history tracking, trunk repair/rewrite, landing calls (`trunk.go`, `trunk_branch.go`, `trunk_history.go`, `trunk_lock.go`, `trunk_release.go`, `trunk_repair.go`, `trunk_rewrite.go`, `trunk_worktree.go`, `landing_call.go`, `landing_call_lifecycle.go`, `post_landing.go`). |
| `internal/heavyproof` (`E18`, landed `07a32212`) | `10` | trunk/proof, replay/gate | Detached heavy background proof supervision, trunk failure linking, automatic revert loop (`heavy_loop.go`, `heavy_link.go`, `heavy_revert.go`, `revert_withdraw.go`). |
| `internal/planner` (`E20`) | `11` | planner/dispatch | Pass planning engine (`Plan`, `Decision`, `Pass`), pending-work projection (`pendingWork`, `readPending`, `foldPendingHistory`), quota/seat shares, red-cap/repair/dirty holds (`plan.go`, `returned_lane.go`, `seat_shares.go`, `quota_continue.go`, `quota_probe.go`, `failover.go`, `backend_availability.go`, `backend_outcomes.go`, `alert_triage.go`). |
| `internal/remotepush` (`E19`) | `12` | fork/remote | Remote git synchronization, refused-push healing, conflict filing and replay (`push_state.go`, `push_refused.go`, `remote_sync.go`, `remote_sync_conflict.go`, `remote_sync_filing.go`, `remote_sync_landing.go`, `remote_sync_recovery.go`, `remote_sync_tree.go`). |
| `internal/whyview` (`E22`) | `13` | planner/why | `Why(...)` explanation rendering and refusal summaries (`why.go`, `why_refusals.go`). |
| `drain` (core) | `14` | loop coordinator, restart/roll | Irreducible tick/pass/examination/in-place-`exec` restart coordinator (`loop.go`, `pass.go`, `once.go`, `command.go`, `trigger.go`, `examine_coordinator.go`, `start_coordinator.go`, `start_stage.go`, `restart.go`, `restart_work.go`, `restart_examination.go`, `restart_judge.go`, `restart_rolling.go`, `pi_roll.go`, `extension_roll.go`, `end_unfinished_runs.go`, `recovery.go`, `live_scale.go`, `settings_reload.go`, `build.go`, `events.go`, `idle.go`, `sync.go`, plus `*_bridge.go` / `*_aliases.go` shims). |

**Why `restart/roll` stays in the `drain` core (not a separate `internal/roll` package):** In-place `syscall.Exec` replacement (`restart.go`, `restart_work.go`, `restart_examination.go`, `pi_roll.go`) shares one coupled concurrency cycle with `Loop.Run`, `Loop.pass`, examination waitgroups, and active worker reattachment. Pure helper pieces of roll verification already live in Layer-0 `internal/rollargs`; extracting the rest into `internal/` would require inverting every coordinator mutex through callback interfaces without reducing coupling. Keeping `restart/roll` in `drain` respects the live `E22` ratchet: `167` allowlisted non-bridge core files, `maxLoopFields = 148`, and `maxLoopMutexes = 22` ([`D-DPD24`](../reference/tillr-drain-package-decomposition.md#D-DPD24)). The earlier `<= 45` / `<= 45` / `<= 8` targets were superseded during `E22`, not implemented.

### 2.2 Strict integer layer DAG and `D-GR47` dependency direction

Every package under `tools/tillr-drain/internal/<pkg>/` declares `// tillr-arch: layer=<N> imports=<csv>` in `doc.go`, checked on every pre-merge run by `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go):

```text
Layer 0:   drainmodel, rollargs, openquestions, invariants, worktreebudget, ... (15 landed)
             │
Layer 1:   boundary, procguard, storelog, runhistory, ciwatch, diffreview, ...  (8 landed)
             │
Layer 2:   policy, gatespans, gateland, pathclaims, joinmerge, splitclosing, ... (10 landed)
             │
Layer 3:   docintake, bgactors, stagelaunch, conflictcheck, postgatereview      (5 landed)
             │
Layer 4:   lanepool (landed), triage (landed), steps (E08, landed)
             │
Layer 5:   desk (E11, landed)
             │
Layer 6:   stager (E13, landed)
             │
Layer 7:   flowgraph (E14, landed)
             │
Layer 8:   judgesettle (E15, landed), fixerloop (E16, landed)
             │
Layer 9:   trunkland (E17, landed)
             │
Layer 10:  heavyproof (E18, landed)
             │
Layer 11:  planner (E20)
             │
Layer 12:  remotepush (E19)
             │
Layer 13:  whyview (E22)
             │
Layer 14:  drain (core)  ◄── imported only by root tillr-drain, tillr-store, tillr-watch
```

**Invariants enforced by `TestArchitecture`:**
1. **Universal [`D-GR47`](../reference/gate.md#D-GR47) ban:** No package under `tools/tillr-drain/...` other than root `tillr-drain` and `drain` itself may import `drain` or root `tillr-drain` in production or test code.
2. **Strict downward imports:** Every `internal/*` import satisfies `target.layer < caller.layer` (except the documented `runhistory` → `storelog` edge).
3. **Thin `drain/*_bridge.go` shims:** `drain` re-exports moved types via `type X = pkg.X` aliases and `<= 10`-line forwarding functions verified by `checkBridgeAST`, keeping external callers (`tools/tillr-drain` root, `tools/tillr-store`, `tools/tillr-watch`) unchanged.
4. **Seam parameterization (`D-DPT2`):** Extracted subsystem functions replace `(l *Loop)` receivers with explicit `drainmodel.Env`, store/git capability interfaces, and pure value types (`Candidate` moved to [`tools/tillr-drain/internal/judgesettle/candidate.go`](../../tools/tillr-drain/internal/judgesettle/candidate.go) in `b4581c72` with an alias in [`tools/tillr-drain/drain/judgesettle_bridge.go`](../../tools/tillr-drain/drain/judgesettle_bridge.go); `Decision`/`Pass` targeted for `internal/planner`).

---

## 3. Process-Global Test Isolation and Native `t.Parallel()` Architecture

### 3.1 Exact classification of all `682` `drain` test files at `b7f6fe90`

Scanning all `682` `*_test.go` files in `tools/tillr-drain/drain/` partitions the test suite into three disjoint buckets:

| Bucket | Test files | Share | Blocking mechanism | Native `t.Parallel()` readiness |
| :--- | ---: | ---: | :--- | :--- |
| **1. Hermetic, immediately parallel-safe** | **`544`** | **`79.8%`** | None - uses `t.TempDir()`, explicit store paths, thread-safe `sync.Once`/`sync.Map` caches | Ready to add `t.Parallel()` immediately once Bucket 2 is fixed |
| **2. Non-`Setenv`/`Chdir`, blocked by package globals** | **`15`** | **`2.2%`** | `10` swapped package function hooks, `3` package timeout vars, `3` atomic counter delta assertions (1 overlap) | Unblocked in Slice `S1` by moving hooks/timeouts to instance config and scoping counters |
| **3. Process-global (`Setenv` / `Unsetenv` / `Chdir`)** | **`123`** | **`18.0%`** | `119` `Setenv`/`Unsetenv`, `5` `Chdir` (`hook_completion_test.go` does both); includes all `4` `os.Stderr`-redirecting trace files | ~`8` genuinely process-global; ~`115` refactored to injected config under [`OQ-DPT1`](#OQ-DPT1) (phased after `S3` if needed) |
| **Total** | **`682`** | **`100.0%`** | `0` uses of `t.Parallel()` at `b7f6fe90` (`419` files calling `t.Parallel()` by `a78cb7ce`: `284` in `drain/`, `135` in `internal/*`) | **`559` (`82.0%`)** parallel-safe after `S1`/`S3`, reaching **`~674` (`98.8%`)** after [`OQ-DPT1`](#OQ-DPT1) |

#### Breakdown of the `123` `Setenv`/`Chdir` files by mutation kind

Files may appear in more than one category when they mutate multiple variables:

- **`PATH` manipulation (`41` files; `59` total env sites):** Prepends a temp `binDir` so `exec.LookPath` finds mock `git`/`tillr-run`/`tillr-gate`/`pi` shims. Replaceable by `ProcessSteps` binary paths or child-only `cmd.Env`.
- **Tillr runtime paths & config (`37` files):** `TILLR_LOOP_STORE`, `TILLR_INSTALL_ROOT`, `TILLR_RUN_BIN`, `TILLR_CONFIG_DIR`, `TILLR_PI_BUILDS_DIR`, `TILLR_REPO_ROOT`, `TILLR_RUN_ID`. Replaceable by explicit fields on `LoopConfig` / `ProcessSteps`.
- **Subprocess stub IPC & test hooks (`29` files):** `STUB_*`, `GATE_*`, `PASS_*`, `WALL_STOP`, `CRASH_STOP`, `WORKER_PIDS`. Replaceable by `ProcessSteps.ChildEnv` merged into `cmd.Env`.
- **Git environment (`19` files):** `GIT_CONFIG_GLOBAL`, `GIT_AUTHOR_DATE`, `GIT_COMMITTER_DATE`, `GIT_CEILING_DIRECTORIES`. Replaceable by passing `cmd.Env` directly on `git` helper invocations.
- **Process restart & roll state (`18` files):** `TILLR_RESTART_REQUEST`, `TILLR_RESTART_FROM`, `TILLR_LAUNCHER`, `ROLL_*`, `SCHEMA_ROLL_*`. Replaceable by `LoopConfig.CarriedRestart` or an injected `GetEnv` hook, except the `2`–`3` true exec/signal tests.
- **SQLite tracing (`15` files):** `TILLR_SQLITE_TRACE` (and `4` overlapping files that also reassign `os.Stderr`: `land_reason_trace_test.go`, `session_trace_queue_test.go`, `session_trace_sink_test.go`, `sync_trace_test.go`). Replaceable by `store.WithTraceWriter(io.Writer)`.
- **System / harness env (`9` files) and credential resets (`3` files):** `HOME`, `XDG_CONFIG_HOME`, `XDG_RUNTIME_DIR`, `AWS_*`, `GITHUB_TOKEN`. Replaceable by injected config paths / mock providers.
- **Working directory (`5` files - genuinely process-global):** `comment_intake_test.go`, `hook_completion_test.go`, `stage_launch_coordinator_test.go`, `step_check_test.go`, `stopped_check_test.go`. Together with `committed_events_main_test.go` (`os.Args[0]` re-exec), `live_scale_stop_test.go`, and `restart_test.go`, these **~`8` files** are genuinely process-global.

#### Historical list of the `15` mutable-global-blocked files at `b7f6fe90` (Slice `S1` - completed in `d6ff560f`)

Slice `S1` landed in `d6ff560f`, replacing these mutable package-global test seams with per-instance injection, removing `os.Setenv` from `process_identity_test.go`'s `init()`, and removing `os.Stderr` reassignment from the `4` trace test files. The seven package-global hook and timeout variables listed below (`removeEndedDirHook`, `endedLaneQueryHook`, `pendingHistoryFoldHook`, `repeatReading`, `signalGrace`, `piFeaturesProbeTimeout`, and `piFeaturesWaitDelay`) were removed in `d6ff560f` and no longer exist under `tools/tillr-drain/`:

1. **Swapped function hooks (`10` files):** `boundary_ordinary_git_test.go` (`land.OwnerHooks.BeforeLastRead`), `ended_item_collect_test.go` and `worktree_collect_test.go` (former `removeEndedDirHook`), `ended_item_lane_test.go` (former `endedLaneQueryHook`), `gathered_test.go`, `pass_trunk_test.go`, `relaunch_claim_test.go`, and `whole_log_test.go` (`writeGatheredHooks`, former `pendingHistoryFoldHook`), `repeated_ending_lock_test.go` (former `repeatReading`), `site_classify_test.go` (`classifyCheck` / `drainmodel.ClassifyCheck`).
2. **Mutable package timeout variables (`2` files outside `Setenv`):** `stopped_by_operator_test.go` (former `signalGrace`), `trunk_repair_lane_restore_test.go` (`boundary.IndexLockWait`, `boundary.IndexLockPollInterval`). *(Plus `landing_capability_test.go` inside the `123` `Setenv` set for former `piFeaturesProbeTimeout` / `piFeaturesWaitDelay`.)*
3. **Global atomic counter delta assertions (`3` files):** `reap_scan_test.go` (`procScans`), `paused_judge_unreadable_test.go` and `pending_cache_test.go` (`pendingEventsFolded`).
4. **Package-init `os.Setenv` hazard (`1` file inside the `123` set, removed in `d6ff560f`):** At `b7f6fe90`, `process_identity_test.go` called `os.Setenv("TILLR_LOOP_STORE", ...)` inside `func init()`, mutating the environment at binary startup before `TestMain`. `d6ff560f` moved that setup into `TestMain` (`committed_events_main_test.go`).

#### Remaining post-`d6ff560f` mutable-global seams at `87a727347712` (`D-DPT8`)

*(Designer's decision; owner may overturn.)* Re-auditing `tools/tillr-drain/` at `87a727347712` (2026-12-16) confirmed that the original `d6ff560f` removals hold. A 2026-12-22 reconciliation at `91e69daa` additionally found newly added package-global swaps using the same three seam families; those callers join `dpt-s1` rather than receiving a new mechanism. The production seams still require per-instance or per-store isolation so the tests touching them run safely alongside parallel tests:

1. **`liveRunWorkers` and co-swapped `currentLoopOwner` / `processInCheckout` probe hooks - inject via `LoopConfig`:**
   - Add three optional function fields under `// Per-instance test seams (nil in production).` in `LoopConfig` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)):
     - `LiveRunWorkers func(path, id string, here *LoopOwner) ([]*runFaceOwner, error)`
     - `CurrentLoopOwner func() (*LoopOwner, error)`
     - `ProcessInCheckout func(p *runFaceOwner, path string) (bool, error)`
     `LoopConfig` carries no `TestArchitecture` field cap, keeping `struct Loop` within `maxLoopFields = 148` (`143` used at `87a727347712`) and `maxLoopMutexes = 22` (`21` used) without smuggling seams through `context.Context`.
   - Add thin `(*Loop)` helper methods (`liveRunWorkers`, `currentLoopOwner`, `processInCheckout`) in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) falling back to the package defaults in [`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go) when `l == nil` or the `LoopConfig` field is `nil`.
   - Route the `(*Loop)` production call sites through these helpers:
     - `(*Loop).heldLaneProcesses` ([`tools/tillr-drain/drain/held_lane_liveness.go`](../../tools/tillr-drain/drain/held_lane_liveness.go)) for `liveRunWorkers` and `processInCheckout`, and `(*Loop).processInLane` ([`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go)) through `l.processInCheckout` (staying `3` lines under `checkBridgeAST`);
     - `(*Loop).observeRunningWithoutRun` ([`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go)) for `currentLoopOwner` and `liveRunWorkers`;
     - `(*Loop).releaseExamination` ([`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go)) for `currentLoopOwner` and `liveRunWorkers`, and `(*Loop).claimCandidateLand` ([`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)) for `currentLoopOwner`;
     - `(*Loop).interruptBuildRun` and `(*Loop).reclaimDetachedGateExaminationsWith` ([`tools/tillr-drain/drain/restart_examination.go`](../../tools/tillr-drain/drain/restart_examination.go)) for `currentLoopOwner` and `liveRunWorkers`;
     - `(*Loop).awaitBuildReader` ([`tools/tillr-drain/drain/runhistory_bridge.go`](../../tools/tillr-drain/drain/runhistory_bridge.go)), replacing `currentLoopOwner()` and `liveRunWorkers(...)` in place so the wrapper stays at `10` lines (`checkBridgeAST` limit);
     - `(*Loop).liveChildProcessChecker` ([`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go)) via an unexported `liveChildProcessCheckerWith` helper shared with exported `LiveChildProcessChecker` so `LiveChildProcessChecker` keeps its exported signature for `gc_face.go` and external callers.
     Standalone `endRunsWithLocator` in [`tools/tillr-drain/drain/stop.go`](../../tools/tillr-drain/drain/stop.go) has no `*Loop` receiver and no test swaps `liveRunWorkers` to intercept it (`rg -n 'liveRunWorkers\s*=' tools/tillr-drain -g '*_test.go'` matches only `worktree_collect_test.go`, `examination_release_test.go`, and `completion_collect_dispatch_test.go`), so `endRunsWithLocator` continues calling `liveRunWorkers` directly. Likewise, `TestTillrLoopDefinitionHookFlagParity` in [`tools/tillr-drain/drain/definition_hook_parity_test.go`](../../tools/tillr-drain/drain/definition_hook_parity_test.go) already runs sequentially in Phase 1 (`t.Setenv("TILLR_INSTALL_ROOT", ...)`) without a `*Loop` and stays unchanged.
   - Migrate all `4` `(*Loop)` test files (`5` tests) that swap `liveRunWorkers` (and co-swapped `currentLoopOwner` / `processInCheckout`) to set `l.cfg.LiveRunWorkers` / `l.cfg.CurrentLoopOwner` / `l.cfg.ProcessInCheckout`: `TestCollectIdleWorktreesScansLiveRunWorkersAtMostOnce` and `TestPeriodicDirGCReportsIncompleteProcessProbeOnce` in [`tools/tillr-drain/drain/worktree_collect_test.go`](../../tools/tillr-drain/drain/worktree_collect_test.go), `TestCandidateReleaseLosesClaimBeforeResetIntent` in [`tools/tillr-drain/drain/examination_release_test.go`](../../tools/tillr-drain/drain/examination_release_test.go), `TestPeriodicDirGCKeepsLandingWorktreeUntilCoordinatorFinishes` in [`tools/tillr-drain/drain/completion_collect_dispatch_test.go`](../../tools/tillr-drain/drain/completion_collect_dispatch_test.go), and `TestStaleLandingReleaseKeepsSuccessorsLease` in [`tools/tillr-drain/drain/landing_and_candidate_guards_test.go`](../../tools/tillr-drain/drain/landing_and_candidate_guards_test.go).
2. **`pendingFolds` (`internalplanner.PendingFolds`) - per-store counter on `PendingHistoryCacheEntry`:**
   - Add `Folds atomic.Int64` to `PendingHistoryCacheEntry` in [`tools/tillr-drain/internal/planner/pending_cache.go`](../../tools/tillr-drain/internal/planner/pending_cache.go) (matching the existing per-store `EventsFolded atomic.Int64` field, because `Why` and `planDefinition` take `*store.Reader` with no `*Loop`).
   - In [`tools/tillr-drain/internal/planner/pass.go`](../../tools/tillr-drain/internal/planner/pass.go), both `ReadPendingHistoryForItems` and `ReadPendingHistoryStateWithHook` keep `PendingFolds.Add(1)` and also increment `PendingHistoryCacheFor(storePath).Folds.Add(1)` whenever a non-empty store path is resolved (preferring `r.StorePath()` and falling back to `runhistory.ReaderStorePath(r)` when empty to avoid extra `PRAGMA database_list` queries on hot paths).
   - Migrate the `3` tests reading `pendingFolds` to assert deltas on `pendingHistoryCacheFor(f.storePath).Folds.Load()`: `TestReclaimEndedItemLanesSkipsPendingFoldAndTempSorts` ([`tools/tillr-drain/drain/ended_item_lane_test.go`](../../tools/tillr-drain/drain/ended_item_lane_test.go)), `TestWhyFoldsPendingHistoryOnce` ([`tools/tillr-drain/drain/why_perf_test.go`](../../tools/tillr-drain/drain/why_perf_test.go)), and `TestMeasureExaminationEventFloodPlanRead` ([`tools/tillr-drain/drain/quota_flood_perf_test.go`](../../tools/tillr-drain/drain/quota_flood_perf_test.go)).
3. **`pausedJudgeReopenFullScans` - per-store counter on `pausedJudgeEligibleCacheEntry`:**
   - Add `fullScans atomic.Int64` to `pausedJudgeEligibleCacheEntry` in [`tools/tillr-drain/drain/paused_judge_unreadable.go`](../../tools/tillr-drain/drain/paused_judge_unreadable.go) (keyed by store path via `pausedJudgeEligibleCacheFor(path)`, because `reopenPausedJudgeUnreadableSnapshotForItems` and `loadPausedJudgeEligibleFull` take `*store.Reader` with no `*Loop`).
   - In `loadPausedJudgeEligibleFull` ([`tools/tillr-drain/drain/paused_judge_unreadable.go`](../../tools/tillr-drain/drain/paused_judge_unreadable.go)), keep `pausedJudgeReopenFullScans.Add(1)` and also increment `pausedJudgeEligibleCacheFor(storePath).fullScans.Add(1)` whenever a non-empty store path is resolved (preferring `r.StorePath()` with `runhistory.ReaderStorePath(r)` fallback, matching `loadPausedJudgeEligibleCached`).
   - Migrate `TestReopenPausedJudgeUnreadableSnapshotCacheAndInvalidation` and `BenchmarkReopenPausedJudgeUnreadableSnapshotCached` in [`tools/tillr-drain/drain/paused_judge_unreadable_test.go`](../../tools/tillr-drain/drain/paused_judge_unreadable_test.go) to read `pausedJudgeEligibleCacheFor(storePath).fullScans.Load()`.

### 3.2 Why a `drain/proctest` sub-package violates `D-GR47` - and the two-mechanism isolation design (`D-DPT3`)

Moving `drain`'s `123` process-global tests into a new sub-package such as `tools/tillr-drain/drain/proctest` is **forbidden by `TestArchitecture`**, because [`D-GR47`](../reference/gate.md#D-GR47) rejects any package under `tools/tillr-drain/...` other than root `tillr-drain` and `drain` itself from importing `drain`.

Instead, two standard Go mechanisms compose cleanly with `D-GR47`:

1. **Cross-package OS process isolation for `internal/*`:** Go compiles every `internal/<pkg>` into its own test binary (`<pkg>.test`) and runs distinct OS processes in parallel under `go test ./...`. Process-global mutations in `drain.test` cannot touch any `internal/<pkg>.test` process, and vice versa.
2. **Within-package Go `testing` Phase 1 / Phase 2 separation (`D-DPT3`):** Within `package drain` (and within any `internal/<pkg>` that retains a sequential test), Go's `testing` runner executes in two strict phases:
   - **Phase 1 (Sequential):** Every top-level `Test*` function runs sequentially in order until it returns (executing all `t.Cleanup` hooks, including `t.Setenv`/`t.Chdir` restoration) or calls `t.Parallel()` (which immediately pauses it).
   - **Phase 2 (Parallel):** Only **after** every Phase 1 sequential test has finished and cleaned up does Go resume the paused `t.Parallel()` tests concurrently up to `-parallel N`.

### 3.3 Mandatory safety invariants and failure modes (`D-DPT4`)

Phase 1 / Phase 2 separation is sound **only** if four invariants hold; violating any of them causes races or panics:

1. **First-line `t.Parallel()` rule:** Every parallel test calls `t.Parallel()` as its very first statement, before reading any environment variable, working directory, or shared cache.
2. **Zero `os.Setenv`/`os.Chdir` in `init()` and zero uncleaned mutations:** Remove `os.Setenv` from `process_identity_test.go`'s `init()`. Every Phase 1 test that mutates env or cwd uses `t.Setenv`/`t.Chdir` (never raw `os.Setenv`/`os.Chdir` without a `t.Cleanup` restore). `TestMain` in `committed_events_main_test.go` sets only read-only baseline env (`TILLR_PI_FEATURES`, `TILLR_RUN_BIN`, `TILLR_DRAIN_TEST_GATE_BIN`, `PATH`) once before Phase 1 and never mutates them after `m.Run()` begins.
3. **No leaked background goroutines across Phase 1 → Phase 2:** A Phase 1 test must wait for every child goroutine or `Loop` background actor it starts before returning, so no goroutine continues reading a restored env var during Phase 2.
4. **No `t.Setenv`/`t.Chdir` in parallel subtests:** Calling `t.Setenv` or `t.Chdir` inside a test or subtest that called `t.Parallel()` panics immediately (`testing: t.Setenv called in parallel test`). A Phase 1 test that uses `t.Setenv` must keep all its `t.Run` subtests sequential; a Phase 2 parallel test may freely call `t.Parallel()` on its subtests.
5. **No `os.Stderr` reassignment in any parallel-reachable path:** Replace `os.Stderr = capture` in the `4` trace tests with an injected `io.Writer` parameter (`D-DPT4`).
6. **Thread-safe shared fixtures stay read-only after init:** `drainBinOnce`, `fixtureStoreTplOnce`, `loopRepoTemplateOnce`, `refusalTemplateOnce` (`sync.Once`), `pendingHistoryCaches` (`sync.Map` keyed by `t.TempDir()`), and `pathclaims.diffCache` (`sync.Mutex`) are already safe under `t.Parallel()` and `-race`.

---

## 4. Gate, Parity, Edge, and Sharding Alignment

Every extraction and test-isolation slice must satisfy four gate mechanics verified at `b7f6fe90`:

1. **Zero-dropped-test parity (`CheckDrainTestParity` in [`tools/tillr-gate/goaffected/parity.go`](../../tools/tillr-gate/goaffected/parity.go)):** Recursively AST-scans `tools/tillr-drain/` at `base` and `head` and enforces `headCounts[name] >= baseCounts[name]` for every top-level `Test*` function. Moving whole `*_test.go` files from `drain/` to `internal/<pkg>/` preserves counts with **zero entries** in [`tools/tillr-drain/retired-tests.json`](../../tools/tillr-drain/retired-tests.json). Renaming, deleting, or converting a top-level `Test*` into a `t.Run` subtest requires a `retired-tests.json` entry and is avoided during migration (`D-DPT5`).
2. **Atomic edge updates ([`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json)):** `TestEdgesFileHonestAndEnvRead` verifies that every test named in `build_tests` or `read_tests` exists in its declared package and that each declared package reads `TILLR_GATE_EDGE_INPUTS`. Moving any edge-listed test into `internal/<pkg>` must update `go-test-edges.json` and include `TestEdgeInputs` in the same commit (`D-DPT5`).
3. **Classification scan & pack mirror:** Any moved `.go` file listed in `classification_scan_test.go` updates all three copies (`tools/gate`, `tools/tillr-gate`, `tools/tillr-drain/drain`) in the same commit; every `tools/tillr*` slice finishes with `just format` and `just pack-sync`.
4. **`DeferredProofPackages` and `shards -k 6`:** Pre-merge execution of extracted `internal/*` packages is governed by [`OQ-DPD1`](../reference/tillr-drain-package-decomposition.md#OQ-DPD1) (settled as Option A: run all extracted `internal/*` packages in pre-merge `go-affected`, measure impact, and adjust; `DeferredProofPackages` in [`tools/tillr-gate/goaffected/select.go`](../../tools/tillr-gate/goaffected/select.go)). After-merge proof (`go-test-tillr-drain`) runs `tools/tillr-gate/shards`, which treats any package with `< 100` tests (`ShardThreshold = 100`) as a single group. Per [`OQ-DPT2`](#OQ-DPT2), `shards` relaxes `-parallel 1` / `GOMAXPROCS=1` for `t.Parallel()`-enabled packages and retires custom sharding as packages shrink below `100` tests, unifying `go-test-tillr-drain` with native `go test ./...`.

---

## 5. Low-Risk, Slice-by-Slice Migration Plan (Trunk Green at Every Slice)

Each slice lands as one or more small, independently verified commits that pass `TestArchitecture`, `CheckDrainTestParity`, `go test -race` on the touched packages, `just format`, and `just pack-sync` (`D-DPT6`):

| Slice | Scope | Depends on | Waits on question | Verification |
| :--- | :--- | :--- | :--- | :--- |
| **S1: Remove mutable-global blockers** | Remove `os.Setenv` from `process_identity_test.go` `init()`; move the `10` swapped function hooks and `3` timeout vars to instance config; replace `4` `os.Stderr` redirects with `io.Writer`; scope the `3` atomic counter assertions. | none | none | `go -C tools/tillr-drain test ./drain -race -run '<touched tests>'` + `TestArchitecture` |
| **S2: Parallelize existing `internal/*`** | Add `t.Parallel()` across hermetic tests in all `40` existing `internal/*` packages (`231` tests). | `S1` | none | `go -C tools/tillr-drain test -race ./internal/...` |
| **S3: Parallelize `544`+ hermetic `drain` tests** | Add `t.Parallel()` in batches (first the `339` loop-free hermetic files, then the remaining `220` loop-exercising hermetic files) while keeping the `123` `Setenv`/`Chdir` files in Phase 1. | `S1` | none | Targeted `go -C tools/tillr-drain test ./drain -race -run '<batch>'` + Phase 1/2 sanity check |
| **S4: Wave 7–8 (`E08` `internal/steps`, `E11` `internal/desk`)** | Extract `internal/steps` (`Layer 4`) and `internal/desk` (`Layer 5`) with thin `drain/*_bridge.go` shims; move loop-free tests with `t.Parallel()`; update `go-test-edges.json` and `classification_scan_test.go` atomically. | `S2` | None ([`OQ-DPD1`](../reference/tillr-drain-package-decomposition.md#OQ-DPD1) settled) | `TestArchitecture` + `go test -race ./internal/steps ./internal/desk` + `TestEdgesFileHonestAndEnvRead` |
| **S5: Wave 9–10 (`E13` `internal/stager`, `E14` `internal/flowgraph`)** | Extract `internal/stager` (`Layer 6`) and `internal/flowgraph` (`Layer 7`), moving loop-free tests with `t.Parallel()`. | `S4` | none | `TestArchitecture` + `go test -race ./internal/stager ./internal/flowgraph` |
| **S6: Wave 11 (`E15` `internal/judgesettle` \|\| `E16` `internal/fixerloop`)** | Extract `internal/judgesettle` (incl. `Candidate` decoupling) and `internal/fixerloop` at `Layer 8` (disjoint file sets; concurrent-safe). | `S5` | none | `TestArchitecture` + `go test -race ./internal/judgesettle ./internal/fixerloop` |
| **S7: Wave 12–16a (`E17`, `E18`, `E20`, `E19`, `E22`)** | Extract `internal/trunkland` (`L9`), `internal/heavyproof` (`L10`), `internal/planner` (`L11`), `internal/remotepush` (`L12`), and `internal/whyview` (`L13`), and apply parent `D-DPD24`'s live core ratchet (`167` allowlisted files, `148` fields, `22` mutexes). **Built.** | `S6` | None ([`OQ-DPD1`](../reference/tillr-drain-package-decomposition.md#OQ-DPD1) settled) | `TestArchitecture` + `go test -race ./internal/...` + `CheckDrainTestParity` |
| **S8: `Setenv` refactoring, `shards` relaxation, test lint, and `E23` graduation** | Refactor the ~`115` parameterizable `Setenv` test files to injected config ([`OQ-DPT1`](#OQ-DPT1), phased after `S3`), relax `-parallel 1` / `GOMAXPROCS=1` in `shards` and retire custom sharding below `100` tests ([`OQ-DPT2`](#OQ-DPT2)), add a standard gate lint rule banning raw `os.Setenv`/`os.Unsetenv`/`os.Chdir` in `*_test.go` ([`OQ-DPT3`](#OQ-DPT3)), and complete `E23` (`DeferredProofPackages` graduation). | `S3`, `S7` | None (all rulings settled) | `go -C tools/tillr-gate test ./goaffected ./shards` + test lint check |

**What done looks like (`D-DPT7`):**
- Editing a file in any extracted `internal/<pkg>` triggers `go-affected` only on that package and its direct dependents (never recompiling or re-running unrelated `drain` subsystems).
- Running `go -C tools/tillr-drain test -race ./internal/...` executes all hermetic sub-package tests in parallel natively with zero `-parallel 1` flags and zero custom sharding.
- `tools/tillr-drain/drain` holds within the parent reference's implemented ratchet (`167` allowlisted non-bridge files, `maxLoopFields = 148`, `maxLoopMutexes = 22`) and runs its hermetic tests concurrently in Phase 2 after Phase 1 sequential process-global tests finish cleanly; `<= 12` genuine process-global test files remain in Phase 1.
- `CheckDrainTestParity` passes with `0` unapproved dropped tests across the entire migration.

---

## 6. Open Questions

None - all open questions are settled in the [Decision Ledger](#7-decision-ledger) below.

---

## 7. Decision Ledger

[`OQ-DPT1`](#OQ-DPT1), [`OQ-DPT2`](#OQ-DPT2), and [`OQ-DPT3`](#OQ-DPT3) are **owner rulings**. Every `D-DPT*` entry below is a **designer's decision (shaped from an operator request) that the owner may overturn**.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-DPT1"></a>[`OQ-DPT1`](#OQ-DPT1) | **Owner ruling.** Refactor the ~`115` parameterizable `Setenv` test files to injected config (`LoopConfig`, `ProcessSteps.ChildEnv`, `store.WithTraceWriter`, `git` `cmd.Env`) so ~`98.8%` of the suite runs with `t.Parallel()`, phasing `B` then `A` (`S3` hermetic parallelization first, then `S8` `Setenv` refactoring) if needed. | 2026-12-01, owner | [§3.1](#31-exact-classification-of-all-682-drain-test-files-at-b7f6fe90), [§5](#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice) | Partial (the known refactors landed, but `91e69daa` still has `56` direct `drain/` process-global test files; `dpt-s8c`, `dpt-s8d`, and `dpt-s8i` reduce this to `<= 12`) |
| <a id="OQ-DPT2"></a>[`OQ-DPT2`](#OQ-DPT2) | **Owner ruling.** Relax `-parallel 1` / `GOMAXPROCS=1` for `t.Parallel()`-enabled packages inside `tools/tillr-gate/shards` and retire custom sharding as packages shrink below `100` tests, unifying `go-test-tillr-drain` with native `go test ./...` (do not throttle for host CPU oversubscription). | 2026-12-01, owner | [§4](#4-gate-parity-edge-and-sharding-alignment), [§5](#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice) | Yes (`b2a94796`) |
| <a id="OQ-DPT3"></a>[`OQ-DPT3`](#OQ-DPT3) | **Owner ruling (Option A).** Ban raw `os.Setenv`/`os.Unsetenv`/`os.Chdir` in `*_test.go` via a standard gate lint rule so tests use `t.Setenv`/`t.Chdir` (which Go's runtime already polices in parallel tests) without overloading `TestArchitecture`. | 2026-12-01, owner | [§5](#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice) | Yes (`74cd969a`, `test-env-lint`) |
| `D-DPT1` | *(Designer's decision, amended 2026-12-22 to follow parent [`D-DPD24`](../reference/tillr-drain-package-decomposition.md#D-DPD24); owner may overturn.)* Align sub-package boundaries with `E08`–`E22`, keep `restart/roll` in the `drain` coordinator, and use the live `E22` anti-decay ratchet (`167` allowlisted non-bridge files, `148` `Loop` fields, `22` mutexes). The pre-extraction `45`/`45`/`8` aspiration is superseded, not an outstanding promise. | 2026-12-01; amended 2026-12-22 | [§2.1](#21-mapping-the-179-remaining-domain-files-to-concrete-sub-packages-d-dpt1) | Yes (`E01`–`E20`, `E22`, `E23`; `E21` superseded) |
| `D-DPT2` | *(Designer's decision; owner may overturn.)* Break the four intra-`drain` coupling hubs by passing `drainmodel.Env` and capability interfaces instead of `(l *Loop)` and moving `Candidate`, `Decision`, and `pendingWork` to extracted packages. | 2026-12-01 | [§2.2](#22-strict-integer-layer-dag-and-d-gr47-dependency-direction) | Yes (`drainmodel.Env`, `Candidate` in `judgesettle`, and planner values/projection in `internal/planner` landed through the completed extraction sequence) |
| `D-DPT3` | *(Designer's decision; owner may overturn.)* Do not create a `drain/proctest` sub-package importing `drain` (prohibited by [`D-GR47`](../reference/gate.md#D-GR47)); isolate process-global tests via `internal/*` OS-process boundaries plus Go's Phase 1 (sequential) / Phase 2 (`t.Parallel()`) contract. | 2026-12-01 | [§3.2](#32-why-a-drainproctest-sub-package-violates-d-gr47---and-the-two-mechanism-isolation-design-d-dpt3) | Yes at mechanism level; `91e69daa` has `520` parallelized test files (`305` `drain/`, `215` `internal/*`) and `56` process-global files still to reduce, with no `drain/proctest` package. |
| `D-DPT4` | *(Designer's decision; owner may overturn.)* Remove `process_identity_test.go`'s `init()` `os.Setenv`, refactor the `15` mutable package-global test blockers (`10` hooks, `3` timeout vars, `3` atomic counter deltas) and `4` `os.Stderr` redirects before enabling `t.Parallel()`, and require first-line `t.Parallel()` + zero leaked goroutines. | 2026-12-01 | [§3.3](#33-mandatory-safety-invariants-and-failure-modes-d-dpt4) | Yes (`d6ff560f`) |
| `D-DPT5` | *(Designer's decision; owner may overturn.)* Preserve `CheckDrainTestParity` via whole-file moves without renaming or deleting `Test*` functions, and update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and `classification_scan_test.go` atomically in the same commit as any moved file. | 2026-12-01 | [§4](#4-gate-parity-edge-and-sharding-alignment) | Yes for the completed `E08`–`E20`/`E22` extraction sequence. |
| `D-DPT6` | *(Designer's decision; owner may overturn.)* Sequence the migration into eight trunk-green slices (`S1`–`S8`), starting with `S1`–`S3` independently of the package extractions, with all policy rulings settled. | 2026-12-01 | [§5](#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice) | Partial (`S1`–`S7` landed; `S8` has shipped sharding, lint, and partial refactors, while `D-DPT8` and the remaining `Setenv` reduction are open) |
| `D-DPT7` | *(Designer's decision, amended 2026-12-22; owner may overturn.)* Define completion by observable outcomes: scoped `go-affected` runs on `internal/*` edits, race-clean native `go test -race ./internal/...`, the parent `D-DPD24` anti-decay ratchet, `<= 12` genuine Phase 1 process-global test files, and zero unapproved dropped tests. | 2026-12-01; amended 2026-12-22 | [§5](#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice) | Partial (`E01`–`E23`, sharding, and substantial `t.Parallel()` work landed; `D-DPT8` and `S8` isolation work remain) |
| `D-DPT8` | *(Designer's decision; owner may overturn.)* Settle per-seam isolation mechanisms for the remaining post-`d6ff560f` mutable/global seams verified at `87a727347712`: inject `liveRunWorkers`, `currentLoopOwner`, and `processInCheckout` via optional `LoopConfig` fields routed through `(*Loop)` helpers and `liveChildProcessCheckerWith` (leaving standalone `endRunsWithLocator` and Phase 1 `TestTillrLoopDefinitionHookFlagParity` unchanged); scope `pendingFolds` via per-store `PendingHistoryCacheEntry.Folds`; and scope `pausedJudgeReopenFullScans` via per-store `pausedJudgeEligibleCacheEntry.fullScans`. | 2026-12-16 | [Remaining post-`d6ff560f` seams](#remaining-post-d6ff560f-mutable-global-seams-at-87a727347712-d-dpt8) | No |
