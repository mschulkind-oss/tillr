---
title: "Gate test concurrency, memory pressure, process priority, and exclusive items"
status: accepted
stage: CURRENT
verified: 2026-12-02
verified_commit: 2127d3a570d1f25943697907ca7d3230364b2ff6
covers:
  - tools/tillr-gate/goaffected/runner.go
  - tools/tillr-gate/shards/edges.go
  - tools/tillr-gate/shards/runner.go
  - tools/tillr-gate/shards/cached.go
  - tools/tillr-drain/internal/procguard/process_priority.go
  - tools/tillr-drain/drain/procguard_bridge.go
  - tools/tillr-drain/drain/steps.go
  - tools/tillr-drain/drain/fixer_gate.go
  - tools/tillr-drain/drain/heavy_loop.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-drain/drain/running_agents.go
  - tools/tillr-drain/drain/settle_judge.go
  - tools/tillr-drain/drain/restart_work.go
  - tools/tillr-drain/drain/pass_observation.go
  - tools/tillr-drain/drain/why.go
  - tools/tillr-drain/why.go
  - tools/tillr-drain/holdrules/holdrules.go
  - tools/tillr-drain/heavyrun/heavy_supervisor.go
  - tools/tillr-drain/internal/gatespans/heavy_steps.go
  - tools/tillr-drain/internal/gatespans/heavy_go.go
  - tools/tillr-item/item/schema.go
  - tools/tillr-item/item/request.go
  - tools/tillr-item/item/companion_plan.go
  - tools/tillr-item/request.go
  - tools/tillr-view/waiting.go
  - tools/gate/elapsed_time.go
tags: [tillr, gate, capacity, concurrency, priority, exclusive, testing, reference]
summary: "How tillr bounds per-invocation test concurrency without cross-run slot pools or memory-pressure polling, starts ready candidate gates one at a time without batching, weights processor share across four work-conserving process classes (repair > proof > gate > worker) via cgroup v2 cpu.weight subgroups or nice, and schedules declared exclusive items solo behind a rank-ordered drain-to-idle barrier with explicit hold reasons."
vantage:
  status-chip: true
---

# Gate test concurrency, memory pressure, process priority, and exclusive items

**Status:** Verified 2026-12-02 against `2127d3a570d1f25943697907ca7d3230364b2ff6`. In [Why it's this way](#why-its-this-way), only rows in [Settled by the owner](#settled-by-the-owner) (`R-GTC1`–`R-GTC5` and [`OQ-GTC1`](#OQ-GTC1)–[`OQ-GTC4`](#OQ-GTC4), quoting the owner's dated words verbatim) are owner rulings; every row in [The designer's decisions](#the-designers-decisions) (`D-GTC1`–`D-GTC15`) is a designer's decision that the owner may overturn.

Scheduling runnable threads across processors belongs to the kernel, protecting the rest of a host belongs to the cgroup the workspace runs in, and a test that fails because the machine is busy is a broken test. Tillr imposes no machine-wide ceiling on concurrent test processes ([`OQ-GTC1`](#OQ-GTC1)), leaves memory enforcement to the kernel and container limits without polling ([`OQ-GTC2`](#OQ-GTC2)), starts each ready candidate gate one at a time without batching ([`OQ-GTC4`](#OQ-GTC4)), and weights processor share among its four process classes (`repair > proof > gate > worker`) using cgroup v2 `cpu.weight` subgroups where writable and `nice` where not ([`OQ-GTC3`](#OQ-GTC3), amended by [`OQ-GR7`](./gate.md#OQ-GR7)). When an item explicitly declares `exclusive` ([`D-GTC12`](#D-GTC12)–[`D-GTC15`](#D-GTC15)), the drain waits for store-recorded in-flight work to finish before starting its nodes and starts nothing else until it ends, naming the blocking work on every hold.

| Component | Lives in |
| :--- | :--- |
| Per-invocation Go shard ceiling and `GOMAXPROCS=1` hygiene | [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) (`MaxShards`), [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go) (`MaxShards`, `maxShardsForCPUs`), [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go), [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go) |
| Startup priority probe, cgroup v2 subgroups, `nice` helper, log line | [`tools/tillr-drain/internal/procguard/process_priority.go`](../../tools/tillr-drain/internal/procguard/process_priority.go) (`InitProcessPriority`, `ProcessPriority.LogLine`, `--tillr-exec-nice`), bridged in [`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go) |
| Session persistence and `tillr drain why` reporting | [`tools/tillr-drain/drain/pass_observation.go`](../../tools/tillr-drain/drain/pass_observation.go) (`refreshSession`), [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go) (`formatWhyProcessPriority`) |
| Four-class child placement across drain steps | [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) (`ProcessSteps.Run`, `startOrAttachDetachedGate`, `superviseDetachedGate`, `Replay`), [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) (`fixerCheck`), [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go) (`JudgeHeavy`), [`tools/tillr-drain/internal/gatespans/heavy_go.go`](../../tools/tillr-drain/internal/gatespans/heavy_go.go) (`JudgeHeavyGo`), [`tools/tillr-drain/heavyrun/heavy_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_supervisor.go) (`runHeavySupervisorGroup`) |
| `exclusive` item storage and intake | [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) (`items.exclusive`), [`tools/tillr-item/request.go`](../../tools/tillr-item/request.go) (`--exclusive`), [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) (`requestInputHash`), [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) |
| `exclusive` active-work detection, barrier, deferral, and holds | [`tools/tillr-drain/drain/running_agents.go`](../../tools/tillr-drain/drain/running_agents.go) (`collectExclusiveState`), [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) (`planPass`, `recordPlannedStart`, `exclusiveBarrier`), [`tools/tillr-drain/drain/settle_judge.go`](../../tools/tillr-drain/drain/settle_judge.go) (`claimSettledCandidateDirect`, `findGateableCandidates`, `claimCandidateGate`), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) (`startHeavy`, `beginHeavyProof`), [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) |
| Elapsed-time test guard | [`tools/gate/elapsed_time.go`](../../tools/gate/elapsed_time.go) |

**Reads with:** [the gate reference](./gate.md) (which owns `go-affected`, the detached landing gate, and the stall watchdog), [landing principles](../design/landing-principles.md) (single-candidate verdicts and three-way squash), [the gate batching research record](../research/gate-batching.md) (schedule comparison and 2026-11-25 burst measurement), and [the vocabulary](../design/tillr-vocabulary.md).

---

## 1. Governing principles and invariants

1. **No fallbacks ([`R-GTC1`](#R-GTC1)).** Chosen mechanisms are enforced directly; a missing or unwritable runtime interface fails loudly naming the path. The single owner-approved exception is the startup selection between cgroup v2 subgroups and `nice` ([`OQ-GTC3`](#OQ-GTC3)); once a loop selects `cgroup` at startup, any runtime failure to place a child into its subgroup still fails loudly naming `<cg_root>/<class>`.
2. **The kernel schedules runnable threads ([`R-GTC5`](#R-GTC5), [`D-GTC1`](#D-GTC1)).** Tillr never reads `/proc/stat`, `cpu.stat`, `/proc/<pid>/stat`, or `/proc/loadavg` to decide whether to start a test process, never estimates load outside itself, and never runs a cross-process slot lock pool (`rg -n 'ENFORCE_SLOT_LIMITS|TestSlotsObserver' tools/` returns nothing). A test that assumes a fast machine is defective test code ([`tools/gate/elapsed_time.go`](../../tools/gate/elapsed_time.go) guards changed test files).
3. **Budgets are targets, stalls end checks, and high load must not fail valid work ([`R-GTC4`](#R-GTC4)).** A test process making steady progress is never killed by a wall-clock deadline because concurrency stretched its gate; the stall watchdog ends only a check that makes no progress ([budgets and the stall watchdog](./gate.md#budgets-and-the-stall-watchdog)).
4. **Work conservation and zero hidden pauses ([`R-GTC2`](#R-GTC2), [`R-GTC3`](#R-GTC3), [landing principle 7](../design/landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)).** Both cgroup v2 `cpu.weight` and POSIX `nice` are purely work-conserving scheduler weights (`cpu.max` is never written). When an `exclusive` item holds work back, every hold records `exclusive-busy`, `exclusive-waiting`, or `exclusive-active` with the blocking work in `deferred_by`.

---

## 2. Test concurrency, shard ceilings, and memory enforcement

### 2.1 Per-invocation fan-out and single-test shard hygiene

Each test-runner invocation bounds only its own fan-out with no cross-run lock pool ([`OQ-GTC1`](#OQ-GTC1)):

- **Per-invocation shard ceiling ([`D-GTC4`](#D-GTC4)).** `MaxShards` in [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) and `MaxShards = maxShardsForCPUs(runtime.NumCPU())` in [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go) both compute `2 * runtime.NumCPU()` when the processor count is positive and `12` otherwise. Unit tests `TestMaxShardsScalesWithCPUCount` in [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go) and [`tools/tillr-gate/shards/cached_test.go`](../../tools/tillr-gate/shards/cached_test.go) pin both.
- **Single-test shard thread hygiene ([`D-GTC3`](#D-GTC3)).** Shards that run one test at a time (`-parallel 1`) set `GOMAXPROCS=1` and `-p 1` in [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go), [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go), and [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go) (pinned by `TestSingleTestShardSetsGOMAXPROCSAndP1` in both packages), avoiding unnecessary Go runtime threads per shard.
- **Shim-free Git fixtures ([`D-GTC3`](#D-GTC3)).** Test runners bypass lane `git` shims and disable `maintenance.auto` and `gc.auto` in their isolated Git configurations so each `git` call spawns one process.
- **Sharded check declarations ([`D-GTC10`](#D-GTC10)).** Every sharded Go suite declaration under [`tools/gate/checks/`](../../tools/gate/checks/) invokes `tillr-gate shards` without `--slot-class` (`rg -n 'slot-class' tools/gate/checks/*.json` returns nothing), and `parseCheckDeclaration` in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) enforces `DisallowUnknownFields()` while setting `Declaration.Kind = file.ID` in memory.

### 2.2 Kernel-only memory enforcement

Processor saturation stretches wall time without corrupting verdicts, whereas memory exhaustion causes thrashing and OOM kills ([`D-GTC2`](#D-GTC2)). Under [`OQ-GTC2`](#OQ-GTC2):

- **Kernel and container limits only.** Memory enforcement stays with the kernel and any `memory.high` or `memory.max` configured on the workspace or container cgroup. Tillr contains no `memory.pressure` polling loop, wait state, or shard pause logic (`rg -n 'memory\.pressure' tools/` returns nothing).
- **Swap occupancy is ignored.** Cold pages sitting in swap (including zram) are not treated as memory contention.

### 2.3 Unbatched per-candidate gates

The loop starts one detached gate per finished candidate as soon as its worker exits, without combining candidates into one tree or holding ready candidates to assemble a batch ([`OQ-GTC4`](#OQ-GTC4)).

- **Single-candidate verdicts and clean attribution.** Each candidate is gated once over its own diff (`(base_sha, head_sha^{tree})`) and merged onto the trunk tip by `Trunk.Squash` ([`tools/tillr-land/land/trunk.go`](../../tools/tillr-land/land/trunk.go)), preserving [landing principles 2](../design/landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once), and [14](../design/landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran).
- **Why bursts do not form behind restarts.** Detached landing gates let the loop replace itself across live gates, and `waitForRestartAnswer` in [`tools/tillr-drain/drain/restart_work.go`](../../tools/tillr-drain/drain/restart_work.go) skips waiting on a running trunk proof when a candidate's gate has passed.
- **Schedule comparison record.** The comparison of immediate per-candidate gates against arrival-order serialization and combined batching, along with the 2026-11-24 and 2026-11-25 measurements, is preserved in [the gate batching research record](../research/gate-batching.md).

---

## 3. Process priority across tillr's four classes

### 3.1 Four work-conserving classes

Four classes of child process compile code and run tests inside a drain, ordered `repair > proof > gate > worker` ([`OQ-GTC3`](#OQ-GTC3), amended by [`OQ-GR7`](./gate.md#OQ-GR7) option B; [`D-GTC5`](#D-GTC5), [`D-GTC11`](#D-GTC11)):

| Order | Class | Processes in the class | cgroup v2 `cpu.weight` | `nice` target (`base` = loop starting niceness; shown for `base = 0`) | Linux per-thread weight at `base = 0` |
| :--- | :--- | :--- | ---: | :--- | ---: |
| 1 (highest) | `repair` | Trunk fixer runs (`IsTrunkFixer`), trunk fixer and revert gates (`IsTrunkFixer` or `IsRevertItem`), and fixer named checks (`fixerCheck`) | `400` | `base + 0` (`0`) | `1024` |
| 2 | `proof` | After-merge trunk proof (`JudgeHeavy`, `JudgeHeavyGo`, `runHeavyLegacy`, and non-fixer `JudgeRequired`) | `200` | `min(19, base + 5)` (`5`) | `335` |
| 3 | `gate` | Non-repair candidate landing gates (`--tillr-gate-supervisor`) and candidate base-check replays (`ProcessSteps.Replay`) | `100` | `min(19, base + 10)` (`10`) | `110` |
| 4 (lowest) | `worker` | Non-fixer `tillr-run exec` runs across all worker seats and every child process they start | `50` | `min(19, base + 15)` (`15`) | `36` |

- Under **cgroup v2 `cpu.weight`** (`400 : 200 : 100 : 50`, or `8 : 4 : 2 : 1`), each step up doubles the whole class's contested processor share regardless of how many threads or test shards a class spawns. When `proof`, `gate`, and `worker` contend without an active `repair`, `proof` receives `4/7` (57%), all `gate` runs share `2/7` (29%), and all `worker` runs share `1/7` (14%).
- Under **`nice`** (`base + {0, 5, 10, 15}` clamped to `19`), non-negative offsets require neither `CAP_SYS_NICE` nor elevated `RLIMIT_NICE`, give each step `1.25^5 ≈ 3.05×` per-thread scheduler weight in Linux's `sched_prio_to_weight` table, and stop at `15` so every class keeps making progress.
- Neither mechanism writes `cpu.max` or parks processes: when the host has idle processors, any class (including a solo `worker`) uses 100% of available capacity.

### 3.2 Startup cgroup v2 probe and operating-jail behavior

Once per loop invocation during `Loop.Run` initialization ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)), `InitProcessPriority` in [`tools/tillr-drain/internal/procguard/process_priority.go`](../../tools/tillr-drain/internal/procguard/process_priority.go) probes cgroup v2 support (defaulting to `/sys/fs/cgroup` and `/proc/self/cgroup`, both overridable on `LoopConfig` for tests) ([`D-GTC6`](#D-GTC6)):

1. **Locate `own_cg` and verify `cpu` controller availability.** Read the unified hierarchy line (`0::<relpath>`) from `/proc/self/cgroup`, resolve `own_cg = filepath.Join(cgroupMount, relpath)`, and verify `cpu` appears in `own_cg/cgroup.controllers`.
2. **Derive a store-scoped subgroup root.** Hash the store identity to `tillr-<hash12>` so loops serving different stores on one host never collide, while an in-place `tillr drain restart` on the same store reuses `<cg_root>` across live detached gates.
3. **Satisfy cgroup v2's no-internal-processes rule.**
   - *Already-delegated parent (`own_cg != cgroupMount`):* when `parent_cg = filepath.Dir(own_cg)` already enables `cpu` in `parent_cg/cgroup.subtree_control`, create `<cg_root> = filepath.Join(parent_cg, "tillr-"+hash12)` (`0o755`) and write `+cpu` to `<cg_root>/cgroup.subtree_control`.
   - *Self-delegated `own_cg`:* otherwise create `own_cg/supervisor` (`0o755`), move all PIDs in `own_cg/cgroup.procs` into `own_cg/supervisor/cgroup.procs`, write `+cpu` to `own_cg/cgroup.subtree_control`, create `<cg_root> = filepath.Join(own_cg, "tillr-"+hash12)`, and write `+cpu` to `<cg_root>/cgroup.subtree_control`.
4. **Create and weight the four class subgroups.** Create `<cg_root>/repair`, `<cg_root>/proof`, `<cg_root>/gate`, and `<cg_root>/worker` (`0o755`), write `400`, `200`, `100`, and `50` to their `cpu.weight` files, and keep each directory descriptor open (`O_RDONLY | O_DIRECTORY | O_CLOEXEC`) for the loop's lifetime.
5. **Select `nice` when cgroups cannot be created.** On missing cgroup v2, missing `cpu` controller, read-only mount (`EROFS`, as on the operating jail's read-only `/sys/fs/cgroup`), or permission/delegation errors (`ENOENT`, `EACCES`, `EPERM`, `EBUSY`), clean up any empty directory created during the probe, read `base = unix.Getpriority(unix.PRIO_PROCESS, 0)`, and select `nice` for the loop's lifetime while recording the failing path and error.
6. **No runtime fallback once `cgroup` is selected ([`R-GTC1`](#R-GTC1)).** If spawning a child into its subgroup descriptor fails after startup selected `cgroup`, the step fails loudly naming `<cg_root>/<class>`.

Tillr never invokes `yolo-cglimit` (`rg -n 'yolo-cglimit' tools/` returns nothing): `yolo-cglimit --cpu PCT` sets a hard `cpu.max` bandwidth cap rather than a work-conserving `cpu.weight` share and cannot delegate per-class subgroups ([`D-GTC6`](#D-GTC6)).

### 3.3 Reporting in the loop log and `tillr drain why`

- **Loop startup log (`ProcessPriority.LogLine`, printed once in `Loop.Run`):**
  - Under `cgroup`: `loop: process priority: cgroup v2 (<cg_root>; cpu.weight repair=400 proof=200 gate=100 worker=50)`
  - Under `nice`: `loop: process priority: nice (repair=0 proof=5 gate=10 worker=15; cgroup unavailable: <path>: <error>)`
- **Session persistence and `tillr drain why` ([`D-GTC7`](#D-GTC7), [`D-GTC11`](#D-GTC11)):** `refreshSession` ([`tools/tillr-drain/drain/pass_observation.go`](../../tools/tillr-drain/drain/pass_observation.go)) writes `ProcessPrioritySummary` (`mechanism`, `cgroup_root` or `unavailable_reason`, and `classes`) to `drain_sessions.process_priority`. `tillr drain why` reads that column inside its read-only store query without probing `/sys/fs/cgroup`, exposes `process_priority` on `WhyAnswer` (`--json`, omitted when no loop is live), and prints one `priority:` line in priority order (`repair=... proof=... gate=... worker=...`) via `formatWhyProcessPriority` ([`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go)).

### 3.4 Launch-site placement and worker child inheritance

Placement occurs once at process spawn ([`D-GTC8`](#D-GTC8)):

- **Loop supervisor and short control commands (`tillr-drain loop`, `Land`, `tillr-item`, `git` plumbing):** stay in `own_cg` (or `own_cg/supervisor`) at `base` niceness so scheduling passes and short squash transactions are never delayed behind builds or test suites.
- **Agent and command runs (`ProcessSteps.Run` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)):** placed in `repair` when `IsTrunkFixer(req.ItemID)` is true, otherwise `worker`. Under `cgroup`, `UseCgroupFD: true` and `CgroupFD: classFD` place the child into `<cg_root>/<class>` inside `clone3` before `execve`. Under `nice`, the child launches through `tillr-drain`'s pre-exec helper (`--tillr-exec-nice <target> -- <argv...>`, calling `unix.Setpriority(unix.PRIO_PROCESS, 0, target)` before `syscall.Exec`), avoiding any `/usr/bin/nice` `PATH` dependency or post-`Start()` race. `tools/tillr-run` sets no fixed `WorkerNiceness` of its own and inherits its caller's priority class.
- **Detached candidate gates, repair gates, fixer checks, and base replays (`startOrAttachDetachedGate`, `superviseDetachedGate`, and `Replay` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go); `fixerCheck` in [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go)):** placed in `repair` when `IsTrunkFixer(candidate.ItemID) || IsRevertItem(candidate.ItemID)` (and for `fixerCheck`, including `JudgeRequired` called from `fixerCheck`), otherwise `gate`.
- **After-merge trunk proof (`JudgeHeavy` in [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), `JudgeHeavyGo` in [`tools/tillr-drain/internal/gatespans/heavy_go.go`](../../tools/tillr-drain/internal/gatespans/heavy_go.go), `runHeavyLegacy` in [`tools/tillr-drain/drain/gatespans_bridge.go`](../../tools/tillr-drain/drain/gatespans_bridge.go), and non-fixer `JudgeRequired` in [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)):** placed in `proof`. `runHeavySupervisorGroup` in [`tools/tillr-drain/heavyrun/heavy_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_supervisor.go) preserves existing `UseCgroupFD` and `CgroupFD` fields on `cmd.SysProcAttr` when setting `Setpgid: true`.
- **Worker child inheritance:** on Linux, both cgroup v2 membership and `nice` are inherited across every `fork`, `clone`, `setsid`, `setpgid`, and `execve`, so every compiler, sub-agent, and test command started by a worker inherits its class without per-command wrappers. `StrippedOuterEnv` in [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go) strips any legacy `GO_TEST_SHARDS_CLASS` environment variable from child shard environments.

---

## 4. Exclusive items that run alone

*Provenance: [`D-GTC12`](#D-GTC12)–[`D-GTC15`](#D-GTC15) are designer's decisions from a filed operator request; the owner may overturn any of them.*

Ordinary items share the host under [`OQ-GTC1`](#OQ-GTC1) and [`OQ-GTC3`](#OQ-GTC3). When a specific item — such as a contention-free benchmark or solo reproduction — requires no other drain work alongside it, it declares the boolean item property `exclusive`.

### 4.1 The `exclusive` property

An item with `exclusive = true` (`false` by default) starts its nodes only when no other ordinary agent, candidate gate, base replay, or trunk proof is running, and nothing else starts until it ends ([`D-GTC12`](#D-GTC12)):

- **Storage and schema:** `items.exclusive` (`INTEGER NOT NULL DEFAULT 0` in [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go)), serialized as `"exclusive"` on `item.record` in [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go), and [`tools/tillr-item/item/stored.go`](../../tools/tillr-item/item/stored.go). Read-only store readers check `pragma_table_info('items')` before selecting `exclusive` so pre-migration stores stay readable without a write lock.
- **Intake surfaces:** `tillr-item request --exclusive` ([`tools/tillr-item/request.go`](../../tools/tillr-item/request.go)), `- **Exclusive:** true|false` in companion plan tasks ([`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go)), and `"exclusive": true` in `tillr-item apply` payloads. `tillr-item request --exclusive` sets `Exclusive: true` and `Express: false` (dispatching as an ordinary item rather than on the express pool) and appends `"exclusive"` to `requestInputHash` ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)) only when `Exclusive` is true so existing non-exclusive request hashes do not change. Split child parts and worker-filed items default to `exclusive = false`.

### 4.2 Store-derived active work and the active window

Per [`R-GTC5`](#R-GTC5), `collectExclusiveState` ([`tools/tillr-drain/drain/running_agents.go`](../../tools/tillr-drain/drain/running_agents.go)) derives active work strictly from the drain's SQLite store and loop state — never from `/proc` or external host processes ([`D-GTC13`](#D-GTC13)). Four classes of store-recorded activity count as other running work:

1. **Active agent or command runs on other items:** unsettled runs on a different `item_id` across leased lanes (`lanes.current_run_id`), unsettled `read_only_runs` rows, active multi-node workflow stages (`WorkflowActiveItemsFromRows`), in-memory `pendingWork` runs, or live `desk-*`, repair, express, and command runs (`RunningAgentsFromRows`), named by `run_id`.
2. **Candidate gates in flight on other items:** sibling items undergoing examination (`pendingWork` with `Examining` or a live `Examiner`, `tick.GatesInFlight`, or a live-session `gate.started` without a subsequent `gate.verdict`, `drain.examined`, or `drain.examination-released`), named `gate:<run_id>`.
3. **Live base replays:** in-memory `activeBaseReplays` or a live-session `drain.base-replay-started` without a matching `drain.base-replay-ended` after the latest `active_replays == 0` marker, named `base-replay:<run_id>`.
4. **Live trunk proofs:** in-memory `heavyRunning` or a live-session `drain.heavy-progress` `"started"` / `"progress"` without a subsequent `"ended"`, named `trunk-proof:<sha>`.

Once an exclusive item dispatches its first node, its **active window** spans every node continuation (`ActionContinue`), evaluator stage, and its own candidate gate and squash landing until the attempt finishes, lands, or settles into a hold with no live run or gate. During that window:

- `planPass` ([`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go)) holds every other item's node starts (`exclusive-active`), and `recordPlannedStart` updates the pass snapshot immediately so a multi-lane pass never co-dispatches an exclusive item alongside another item in the same tick;
- mechanical settlement (`ActionSettle`) of sibling runs that already exited still records their completion, while non-exclusive settled candidates defer starting their pre-merge gates (`claimSettledCandidateDirect`, `findGateableCandidates`, and `claimCandidateGate` in [`tools/tillr-drain/drain/settle_judge.go`](../../tools/tillr-drain/drain/settle_judge.go));
- `startHeavy` and `beginHeavyProof` ([`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go)) defer starting a new after-merge trunk proof while keeping `heavyWanted` set so the proof starts as soon as the exclusive item ends.

### 4.3 Rank-ordered drain-to-idle scheduling, holds, and throughput cost

`planPass` schedules `exclusive` items in `dispatchorder.Promote` order with a rank-ordered drain-to-idle barrier ([`D-GTC14`](#D-GTC14), [`D-GTC15`](#D-GTC15)):

1. **Items ranked ahead of an exclusive item dispatch normally.** `recordPlannedStart` adds their planned runs to the pass's running-work set so the exclusive item sees them in the same tick and holds on `exclusive-busy`.
2. **Only a ready exclusive item raises the barrier.** Readiness checks (`blocked`, `dependency-open`, `open-questions`, `workflow-invalid`, `backend-closed`, `trunk-red`, etc.) run before the `exclusive` check; an unready exclusive item holds on its own readiness reason without setting `exclusiveBarrier`. When it is ready and holds solely because other work is running (`exclusive-busy`), it sets `exclusiveBarrier = <item_id>`, holding lower-ranked ready items on `exclusive-waiting` so running work drains to zero without starving the exclusive item.
3. **Explicit hold reasons and movers.** Registered in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), recorded in `dispatches`, and surfaced in `tillr drain why` and `tillr view waiting`:
   - `exclusive-busy`: ready exclusive item waiting for active work (`deferred_by` lists blocking `run_id`s, `gate:<run_id>`, `base-replay:<run_id>`, or `trunk-proof:<sha>`).
   - `exclusive-waiting`: ready item ranked behind a draining-to-idle exclusive item (`deferred_by` names that exclusive item).
   - `exclusive-active`: ready item held while an exclusive item is running (`deferred_by` names the active exclusive item or run).

**Throughput cost.** On an $L$-lane drain, for a ready exclusive item of solo duration $T_{\text{excl}}$ reaching the front while in-flight work has maximum remaining duration $T_{\text{drain}}$, foregone ordinary lane capacity is bounded above by $(L - 1)(T_{\text{drain}} + T_{\text{excl}})$ lane-minutes (drain-down shadow plus solo execution window), paid only when an item explicitly sets `exclusive = true`.

---

## 5. Current values

Verified at `2127d3a570d1f25943697907ca7d3230364b2ff6`.

| Parameter | Value | Defined in |
| :--- | :--- | :--- |
| Per-invocation shard ceiling (`MaxShards`) | `2 * runtime.NumCPU()` (`12` when `<= 0`) | [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go), [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go) |
| Single-test shard thread hygiene | `GOMAXPROCS=1`, `-p 1`, `-parallel 1` | [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go), [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go), [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go) |
| Process class priority order | `repair > proof > gate > worker` | `ProcessClassOrder` in [`tools/tillr-drain/internal/procguard/process_priority.go`](../../tools/tillr-drain/internal/procguard/process_priority.go) |
| cgroup v2 `cpu.weight` values | `repair=400`, `proof=200`, `gate=100`, `worker=50` | `processClassWeights` in [`tools/tillr-drain/internal/procguard/process_priority.go`](../../tools/tillr-drain/internal/procguard/process_priority.go) |
| POSIX `nice` offsets (clamped to `19`) | `repair=+0`, `proof=+5`, `gate=+10`, `worker=+15` | `ProcessClassNiceOffsets` in [`tools/tillr-drain/internal/procguard/process_priority.go`](../../tools/tillr-drain/internal/procguard/process_priority.go) |
| Exclusive hold reasons | `exclusive-busy`, `exclusive-waiting`, `exclusive-active` | [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) |

---

## Why it's this way

### Settled by the owner

| ID | Ruling | Date | Settled in |
| :--- | :--- | :--- | :--- |
| <a id="R-GTC1"></a>`R-GTC1` | **No fallbacks.** *"If something fails, you fix it. If it fails loudly, you fix it. You don't hide it with a fallback."* See also [no automatic move to another model](../design/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27). [`OQ-GTC3`](#OQ-GTC3) records the owner's single explicit exception (`cgroup` at startup, `nice` when cgroups are not available). | 2026-11-20 | [§1](#1-governing-principles-and-invariants), [§3.2](#32-startup-cgroup-v2-probe-and-operating-jail-behavior) |
| <a id="R-GTC2"></a>`R-GTC2` | **Lane count is judged by wasted work.** *"the reason why we have fewer lanes is because we're wasting a lot of work by having Lots of conflicts, rework, red trunks, all that stuff ... the amount of time waiting was sort of a proxy for that, but not the primary thing I care about."* | 2026-11-21 | [§1](#1-governing-principles-and-invariants), [§3.1](#31-four-work-conserving-classes) |
| <a id="R-GTC3"></a>`R-GTC3` | **Every unexplained pause is a bug.** *"There shouldn't be random pauses, and if there is, that's a bug that you fix."* | 2026-11-20 | [§1](#1-governing-principles-and-invariants), [§4.3](#43-rank-ordered-drain-to-idle-scheduling-holds-and-throughput-cost) |
| <a id="R-GTC4"></a>`R-GTC4` | **Budgets are targets, stalls end checks, and load must not fail valid work.** *"target budgets, watch for stalls, but don't let 'load is high' cause failures that would otherwise finish just fine."* | 2026-11-17 | [§1](#1-governing-principles-and-invariants), [the gate reference](./gate.md#budgets-and-the-stall-watchdog) |
| <a id="R-GTC5"></a>`R-GTC5` | **The kernel schedules runnable threads; no limit is inferred from load.** *"What does it mean for a core to be in use? I've never heard of any program scheduling cores and claiming that they're in use and allocating them. […] the whole point of a kernel is to schedule these things."* *"if that test assumes a fast machine, that test is broken. […] pick something responsible based on the number of processors, like two times the number of processors or something like that, and just do it. Unless we're hitting memory pressure, more of them is not an issue, and I can apply cgroups to workspaces and jails […] I don't want you guessing about external loads. […] But prioritizing within our own machinery, that's something that's potentially useful, if we have a reason to think that that is useful."* | 2026-11-24 | [§1](#1-governing-principles-and-invariants), [§4.2](#42-store-derived-active-work-and-the-active-window) |
| <a id="OQ-GTC1"></a>[`OQ-GTC1`](#OQ-GTC1) | **No machine-wide limit on concurrent test processes; delete the unused lock pool and `ENFORCE_SLOT_LIMITS` (option A).** *"1. A 2. A. swap means nothing. 3. we should use cgroups if available, can fallback to nice, yolo-cgroups gives you full access I think. do your best."* Cross-run slot locks and `TestSlotsObserver` were removed in `7e896facad` and `606b43306d`. | 2026-11-25 | [§2.1](#21-per-invocation-fan-out-and-single-test-shard-hygiene) |
| <a id="OQ-GTC2"></a>[`OQ-GTC2`](#OQ-GTC2) | **Memory enforcement stays in the kernel and container limits, and swap in use is not a signal (option A).** *"1. A 2. A. swap means nothing. 3. we should use cgroups if available, can fallback to nice, yolo-cgroups gives you full access I think. do your best."* No `memory.pressure` polling code exists; swap occupancy is ignored. | 2026-11-25 | [§2.2](#22-kernel-only-memory-enforcement) |
| <a id="OQ-GTC3"></a>[`OQ-GTC3`](#OQ-GTC3) | **Weight processor share `repair > proof > gate > worker` with cgroup v2 `cpu.weight` subgroups when writable, and `nice` when not (class order amended 2026-11-25 by [`OQ-GR7`](./gate.md#OQ-GR7) option B).** Initial ruling: *"3. we should use cgroups if available, can fallback to nice, yolo-cgroups gives you full access I think. do your best."* Amended later on 2026-11-25 after [proof vs. gate contention measurements](./gate.md#measured-proof-vs-gate-contention-2026-11-25) (`76%`–`83%` of high-contention proof wall time from CPU contention with `go-affected` gates): *"GR4. B. GR5. A. your choice if ti changes. not high stakes. GR6. A. GR7. B"*, swapping `proof` ahead of `gate` with no cap on concurrent gates. | 2026-11-25; amended 2026-11-25 | [§3](#3-process-priority-across-tillrs-four-classes) |
| <a id="OQ-GTC4"></a>[`OQ-GTC4`](#OQ-GTC4) | **Gates are not batched or queued in arrival order.** *"ok, so let's not batch. close it with a resaerch report recorded for the future I guess?"* Candidates are gated one at a time as they become ready; recorded in [the gate batching research record](../research/gate-batching.md). | 2026-11-25 | [§2.3](#23-unbatched-per-candidate-gates) |

### The designer's decisions

None of these is an owner ruling, and the owner may overturn any of them.

| ID | Decision | Date | Settled in |
| :--- | :--- | :--- | :--- |
| <a id="D-GTC1"></a>`D-GTC1` | Tillr never samples processor load, estimates outside load, or leases capacity. **Rejected:** admission by `/proc/stat` or `cpu.stat` headroom; throttling on load average; keeping `ENFORCE_SLOT_LIMITS` or `TestSlotsObserver`. | 2026-11-24 | [§1](#1-governing-principles-and-invariants), [§2.1](#21-per-invocation-fan-out-and-single-test-shard-hygiene) |
| <a id="D-GTC2"></a>`D-GTC2` | Memory pressure is the only dynamic resource where overcommitment can kill work in progress; processor saturation only stretches wall time. **Rejected:** acting on run-queue depth, processor use, swap occupancy, or stretched wall time. | 2026-11-24 | [§2.2](#22-kernel-only-memory-enforcement) |
| <a id="D-GTC3"></a>`D-GTC3` | Per-process hygiene (`GOMAXPROCS=1` and `-p 1` on `-parallel 1` shards; shim-free real `git` with maintenance off in test fixtures) is independent of any cross-run limit. Built in `606b43306d`. | 2026-11-24 | [§2.1](#21-per-invocation-fan-out-and-single-test-shard-hygiene) |
| <a id="D-GTC4"></a>`D-GTC4` | `MaxShards` scales as `2 * runtime.NumCPU()`, defaulting to `12` when processor count cannot be read (originally set for `go-affected` and now shared by both `goaffected` and `shards`). **Rejected:** a fixed `12`; inferring shard counts from host load. | 2026-11-24 | [§2.1](#21-per-invocation-fan-out-and-single-test-shard-hygiene) |
| <a id="D-GTC5"></a>`D-GTC5` | Class weights under `cgroup` are `repair=400`, `proof=200`, `gate=100`, `worker=50` (`cpu.weight`); under `nice`, targets are `min(19, base + {0, 5, 10, 15})` in order `repair, proof, gate, worker` (amended by [`D-GTC11`](#D-GTC11) per [`OQ-GR7`](./gate.md#OQ-GR7) option B). Both are strictly work-conserving (`cpu.max` is never written). **Rejected:** negative nice values requiring `CAP_SYS_NICE`; `SCHED_IDLE` or `cpu.max` hard ceilings. | 2026-11-25; amended 2026-11-25 | [§3.1](#31-four-work-conserving-classes) |
| <a id="D-GTC6"></a>`D-GTC6` | Probe cgroup v2 once at `Loop.Run` startup under store-scoped `tillr-<hash12>`, handling both an already-delegated parent and a self-delegated `own_cg` vacated into `own_cg/supervisor`, selecting `nice` on missing/read-only/undelegated cgroup v2 with no runtime fallback thereafter, and never calling `yolo-cglimit`. **Rejected:** wrapping commands in `yolo-cglimit --cpu` (hard `cpu.max` cap); re-probing per spawn; silent runtime fallback from `cgroup` to `nice`. | 2026-11-25 | [§3.2](#32-startup-cgroup-v2-probe-and-operating-jail-behavior) |
| <a id="D-GTC7"></a>`D-GTC7` | Log the active priority mechanism once in `Loop.Run`, persist it in `drain_sessions.process_priority`, and report it read-only in `tillr drain why` in priority order (`repair=... proof=... gate=... worker=...`, amended by [`D-GTC11`](#D-GTC11)). **Rejected:** per-tick/per-child logging; probing `/sys/fs/cgroup` inside `tillr drain why`. | 2026-11-25; amended 2026-11-25 | [§3.3](#33-reporting-in-the-loop-log-and-tillr-drain-why) |
| <a id="D-GTC8"></a>`D-GTC8` | Place `ProcessSteps.Run` (`repair` or `worker`), detached gates / `fixerCheck` / `Replay` (`repair` or `gate`), and `JudgeHeavy` / `JudgeHeavyGo` / `runHeavyLegacy` / non-fixer `JudgeRequired` (`proof`) at spawn via `UseCgroupFD` (`CLONE_INTO_CGROUP`, preserved in `runHeavySupervisorGroup`) or pre-exec `--tillr-exec-nice`, removing fixed `WorkerNiceness` in `tillr-run` so worker test commands inherit priority from the kernel. **Rejected:** post-`Start()` `Setpriority` races; wrapping `go test` invocations. | 2026-11-25 | [§3.4](#34-launch-site-placement-and-worker-child-inheritance) |
| <a id="D-GTC9"></a>`D-GTC9` | Shipped four-class priority and slot-pool cleanup (`606b43306d`, `cc942901`) separately from the [`OQ-GR7`](./gate.md#OQ-GR7) `proof`/`gate` swap ([`D-GTC11`](#D-GTC11)). | 2026-11-25 | [§3.1](#31-four-work-conserving-classes) |
| <a id="D-GTC10"></a>`D-GTC10` | **From a filed operator request.** Removed `--slot-class proof` from [`tools/gate/checks/go-test-gate.json`](../../tools/gate/checks/go-test-gate.json) (`824d704e`) and added no `"kind"` key (enforced by `DisallowUnknownFields()` in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go)). **Rejected:** re-adding `--slot-class` after [`OQ-GTC1`](#OQ-GTC1); adding `"kind"` to check JSON files. | 2026-11-25, designer | [§2.1](#21-per-invocation-fan-out-and-single-test-shard-hygiene) |
| <a id="D-GTC11"></a>`D-GTC11` | **From a filed request.** Carried out [`OQ-GR7`](./gate.md#OQ-GR7) option B by swapping `ProcessClassProof` ahead of `ProcessClassGate` in `ProcessClassOrder`, `processClassWeights` (`400/200/100/50`), `ProcessClassNiceOffsets` (`0/5/10/15`), `LogLine`, and `formatWhyProcessPriority`, with no cap on concurrent gates. **Rejected:** swapping `nice` without updating `cpu.weight` or log order; capping concurrent gates. | 2026-11-25, designer | [§3.1](#31-four-work-conserving-classes), [§3.3](#33-reporting-in-the-loop-log-and-tillr-drain-why) |
| <a id="D-GTC12"></a>`D-GTC12` | **From a filed operator request.** Added `items.exclusive` (`INTEGER NOT NULL DEFAULT 0`), `"exclusive"` on `item.record`, `--exclusive` on `tillr-item request` (`Exclusive: true`, `Express: false`, conditional `"exclusive"` in `requestInputHash`), and `- **Exclusive:** true|false` in companion plans, with `pragma_table_info('items')` read-only compatibility. **Rejected:** legacy HTML item comments; express-pool dispatch for exclusive requests; changing non-exclusive hashes. | 2026-11-30, designer | [§4.1](#41-the-exclusive-property) |
| <a id="D-GTC13"></a>`D-GTC13` | **From a filed operator request.** Derived other running work in `collectExclusiveState` strictly from the SQLite store and loop state (other runs, `gate:<run_id>`, `base-replay:<run_id>`, `trunk-proof:<sha>`) per [`R-GTC5`](#R-GTC5), holding the exclusive active window through continuations and its own gate/landing while deferring non-exclusive gates and new trunk proofs and preserving `ActionSettle`. **Rejected:** `/proc` or host-process sampling; releasing exclusivity between workflow nodes; blocking `ActionSettle`. | 2026-11-30, designer | [§4.2](#42-store-derived-active-work-and-the-active-window) |
| <a id="D-GTC14"></a>`D-GTC14` | **From a filed operator request.** Scheduled `exclusive` items with a rank-ordered drain-to-idle barrier (`exclusiveBarrier`) in `planPass`: ahead items dispatch normally (`recordPlannedStart` prevents same-tick co-dispatch), unready exclusive items raise no barrier, and a ready `exclusive-busy` item holds lower-ranked ready items on `exclusive-waiting`, bounding foregone ordinary capacity to $(L - 1)(T_{\text{drain}} + T_{\text{excl}})$. **Rejected:** opportunistic wait (starves under staggered completions); freezing the queue for unready or lower-ranked exclusive items. | 2026-11-30, designer | [§4.3](#43-rank-ordered-drain-to-idle-scheduling-holds-and-throughput-cost) |
| <a id="D-GTC15"></a>`D-GTC15` | **From a filed operator request.** Registered explicit hold reasons and movers (`exclusive-busy`, `exclusive-waiting`, `exclusive-active`) per [`R-GTC3`](#R-GTC3) across `holdrules`, `contract`, `tillr drain why`, and `tillr view waiting`. **Rejected:** reusing generic `lanes-full` or nameless holds. | 2026-11-30, designer | [§4.3](#43-rank-ordered-drain-to-idle-scheduling-holds-and-throughput-cost) |
