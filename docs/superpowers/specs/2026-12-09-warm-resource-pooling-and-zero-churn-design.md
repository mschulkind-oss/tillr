# Warm Resource Pooling, 3-Tier Storage Placement, and Zero-Churn Execution

**Date:** 2026-12-09  
**Status:** Ready for owner approval (builder check complete)  
**Scope:** Incremental rollout via `tillr-drain dispatch-scope --sources request`

---

## 1. Intent and Why Now

Running `tillr` at high concurrency (`--lanes 20`) was destroying host btrfs I/O performance: live host diagnostics (`TILLR-86`) caught 22 processes serialized in `D`-state on `btrfs_tree_lock_nested` while NVMe hardware was only 32% busy. The root cause was mass inode creation and deletion on the workspace btrfs filesystem, compounded by unbounded concurrent gate bursts and a 1.8 GB `state.db` / 358 MB WAL.

Auditing the full lifecycle of an item and its landing on `HEAD` (`26e07daf`) showed exactly where worktrees and mass file churn happen:

1. **Stage & Run (per-item btrfs churn):**
   - `tools/tillr-drain/drain/stage.go` creates a brand-new `git worktree add` on btrfs per item (`.tillr/lanes/<item-id>/worktree`, plus per-node worktrees) and `drain/ended_item_lane.go` deletes them via `git worktree remove --force` + `rm -rf`.
   - Because `--worktree-count` was deprecated and `--worktree-disk-budget` defaults to `4 GiB * --lanes` (80 GiB at 20 lanes), 464 lane worktrees piled up (218 already terminal, 241 idle).
   - `pi-subagents` also left finished worktrees under the jail's durable worktree directory.
2. **Gate & Test Shards (btrfs + tmpfs churn):**
   - `tools/tillr-gate/shards/cached.go` and `cli.go` create and delete `.go-shards-bin-*`, `.go-bin-cache-*`, `.go-link-cache-*`, and `go-shards-*` under `durable/` (on btrfs) on every sharded gate.
   - `tools/tillr-drain/drain/replay_pool.go` was already fixed in `f90ed6fe` (Phase 1 of `TILLR-86`) to pool warm replay worktrees in `/tmp/tillr-ephemeral`.
   - `tools/tillr-drain/internal/mechanic/suite.go` still runs per-invocation `git worktree add/remove` on btrfs.
   - Unbounded concurrent `go-affected` gates spawned ~500 short-lived test-fixture processes at once when 20 lanes gated simultaneously.
3. **Land (already clean):**
   - `tools/tillr-land/land/owner.go` uses git index plumbing (`update-index`, `write-tree`, `commit-tree`) with no full worktree and only tiny `/tmp/tillr-merge-*` temp dirs.
4. **Post-Merge, Heavy Proof, Revert, Fixer, and Question Checks (all still btrfs add/remove):**
   - `heavyrun/heavy.go` (`.rolling/worktree`), `drain/heavy_revert.go` (`.revert/worktree`, `.disable/worktree`), `drain/fixer_gate.go`, `drain/fixer_resolve.go`, `drain/flaky_repair.go`, and `drain/owner_question.go` all create and remove detached worktrees on btrfs.

## 2. Goals, Non-Goals, and Anti-Goals

### Goals
- **Eliminate steady-state mass file creation and deletion** on the workspace filesystem by pooling and reusing worktrees, dependency trees (`node_modules`, `.venv`, `target`), compiler/package caches, and `pi` backend startup artifacts.
- **Reuse worktrees on every tier (including `tmpfs`)** via in-place `git reset --hard` + selective clean, because reusing a warm worktree is faster even in RAM.
- **Enforce strict 3-tier storage placement with safe, conservative spillover** so the design works across machines with different disk/RAM sizes and different repository sizes.
- **Roll out incrementally in `requests-only` mode** (`tillr-drain dispatch-scope --sources request`), landing one targeted fix at a time, rolling live, and verifying host I/O drops (with `@sysadmin` eBPF telemetry on `TILLR-86`) before advancing.

### Non-Goals
- Rewriting `tillr-land` (it already uses in-index git plumbing with no full worktree).
- Pausing/suspending gate processes via `SIGSTOP`/`SIGCONT` (wall-clock timeouts keep ticking and held git/SQLite locks stay frozen).
- Hard-coding host-specific RAM or disk sizes (such as `matt-desktop`'s 63 GB `/tmp`).

### Anti-Goals
- **Never put meaningful in-progress work on Tier 1 (`tmpfs`).** The owner must be able to restart the jail at any time without losing committed or in-progress lane work. Losing part of an ephemeral gate or replay is acceptable; losing a worker lane's state is not.
- **Never spill downward in durability (Tier 2 -> Tier 1).** Capacity spillover only moves to a higher tier number (Tier 1 -> Tier 2), never onto volatile RAM.
- **Never bury a tiny/fast change behind multi-minute Go gates** when bounding gate concurrency.

## 3. Storage Tiers and Conservative Spillover Rules

| Tier | Backing medium | Survives restart? | Backed up? | What lives here |
|---|---|---|---|---|
| **Tier 1 (Ephemeral RAM)** | `tmpfs` (`/tmp` or `TILLR_EPHEMERAL_DIR`) | No | No | Throwaway detached checkouts (`.replay`, `.rolling`, `.revert`, `.disable`, `fixer_gate`, `fixer_resolve`, `flaky_repair`, `owner_question`, `mechanic-suite`) and `tillr-gate/shards` temp dirs (`.go-shards-bin-*`, `.go-bin-cache-*`, `.go-link-cache-*`, `go-shards-*`). |
| **Tier 2 (Local Fast Scratch)** | Local scratch disk (`TILLR_SCRATCH_DIR`, defaulting to a local durable scratch subdirectory or `<root>/.tillr/scratch`; ready for a dedicated XFS `/work` mount) | Yes | No | Warm lane worktree pool (`slot-0..slot-N`) with preserved dependency trees (`node_modules`, `.venv`, `target`), shared language/package caches (`GOCACHE`, `GOMODCACHE`, `UV_CACHE_DIR`, `NPM_CONFIG_CACHE`, `PNPM_STORE_DIR`, `CARGO_HOME`), run logs, and split `telemetry.db`. |
| **Tier 3 (Durable State)** | Primary workspace volume | Yes | Yes (`restic`) | Primary checkout, `.git` object store, `.tillr/state.db`, `profiles/`, `intake/`. |

### Tier Ordering and Conservative Spillover
- Tiers are strictly ordered `Tier 1 -> Tier 2 -> Tier 3`.
- Before allocating or growing a pool slot in **Tier 1**, check available free space against a conservative headroom floor (both a percentage floor and an absolute minimum free-bytes floor, configurable via env vars `TILLR_EPHEMERAL_DIR`, `TILLR_SCRATCH_DIR`, `TILLR_TIER1_MIN_FREE_BYTES`, `TILLR_TIER1_MIN_FREE_PCT` and `.tillr.toml` `[storage]`, defaulting to `max(25% of fs, 2 GiB)` remaining after estimated checkout size). *(Builder-check call: re-evaluated per new slot creation; existing warm slots stay put until pruned. If Tier 2 is also low on space, evict idle slots first, then pause new dispatch cleanly with an alert rather than filling the disk.)*
- If Tier 1 lacks conservative headroom, **promote (spill) the allocation to Tier 2** (never fail silently, and never spill Tier 2 work down to Tier 1).
- Future tiers (e.g., Tier 2a local NVMe scratch vs. Tier 2b bulk scratch) can be added by increasing tier numbers without breaking the ordering rule.

## 4. Approaches Considered

1. **Approach A — Incremental 5-Step Rollout in `requests-only` Mode (Chosen):**
   Keep the full backlog paused via `tillr-drain dispatch-scope --sources request`, run a small controlled lane count (`4–6`), and land 5 targeted, independently verifiable fixes one by one — rolling live and measuring host I/O after each step.
   - *Trade-offs:* Each step is small, low-risk, and immediately makes the next step faster; avoids big-bang regressions across `boundary.check` and `ended_item_lane`.
2. **Approach B — Big-Bang 3-Tier Storage & Lane-Pool Rewrite:**
   Rewrite `stage.go`, `worktreebudget`, `heavyrun`, and `tillr-gate` together before restarting the drain.
   - *Trade-offs:* Unified abstraction upfront, but too large to dogfood incrementally and high risk of subtle regressions.
3. **Approach C — Move Per-Item `.tillr/lanes` to `/tmp` + Tight Eviction:**
   Leave per-item worktree creation intact and move everything into `/tmp`.
   - *Trade-offs:* Violates the durability anti-goal (loses lane work on jail restart), fails on smaller `/tmp` hosts, and loses cross-item dependency tree reuse.

**Why Approach A:** Directly fixes the worst host I/O bottlenecks first while dogfooding each improvement through a quiet, strictly sequenced `requests-only` drain.

## 5. Decided 5-Step Rollout Sequence

1. **Step 1 — Stabilize Gate Bursts & Baseline Hygiene (ready to land now):**
   - Land the already-implemented 3-tier priority-ordered gate semaphore (`c3e3d164c725`):
     - Fast/tiny gates (docs/Markdown/config-only changes touching no code packages) bypass the heavy cap via dedicated fast slots so tiny changes are never buried behind 5-minute Go suites.
     - Express and trunk-repair gates get `2` dedicated reserved slots plus priority admission onto any released ordinary slot.
     - Ordinary heavy gates cap at `--max-concurrent-gates` (default `4`), queued strictly by item rank/`place`.
   - Terminal worktree pruning (`218` dead lane worktrees + `12` old subagent worktrees already pruned, `492 -> 243`).
   - Roll binaries and restart the drain in `tillr-drain dispatch-scope --sources request` at `--lanes 4` (or `6`).

2. **Step 2 — Move `tillr-gate/shards` Scratch Off btrfs to Tier 1 (`tmpfs`) with Reuse:**
   - Relocate `.go-shards-bin-*`, `.go-bin-cache-*`, `.go-link-cache-*`, and `go-shards-*` out of btrfs `durable/` into Tier 1 (`TILLR_EPHEMERAL_DIR`, spilling to Tier 2 if headroom is low).
   - *(Builder-check call)* Reuse warm shard bin/link cache directories **1-to-1 per concurrent gate slot** (bounded by `--max-concurrent-gates`), avoiding cross-gate locking races and binary corruption while keeping Tier-1 RAM bounded.

2b. **Step 2b — Automatic Startup Worktree Self-Cleanup Across All Jails:**
   - On `tillr-drain loop` startup reconciliation, automatically sweep `<lane-root>/<item>/worktree`: remove all worktrees belonging to terminal items (`landed`, `closed`, `resolved-elsewhere`, or absent from store) and all non-running, git-clean idle worktrees (`in-queue`, `blocked`; dirty ones are `preserve`d to a git ref first, then removed), followed by `git worktree prune`.
   - Deploying this binary causes every consumer jail to clean up its own accumulated worktrees automatically on its next drain start with zero manual intervention (and doubles as the automatic migration hook into Step 4's warm lane pool).

2c. **Step 2c — Eliminate `.git/tillr-gate/` `fsync()` Storms & Move `goaffected`/`tree_check` Scratch to Tier 1:**
   - Move rebuildable gate verdict and result caches (`tools/tillr-gate/internal/testverdicts/store.go` and `tools/tillr-gate/memory.go`) out of Tier-3 `.git/tillr-gate/` onto Tier 2 (`TILLR_SCRATCH_DIR`, falling back cleanly) and drop per-file `fsync()` (`tmp.Sync()` / `file.Sync()`) on rebuildable cache entries so concurrent gates stop triggering btrfs tree-log sync storms (`btrfs_tree_lock_nested`).
   - Route `tools/tillr-gate/tree_check.go` (`fast-tree-*`) and `tools/tillr-gate/goaffected/runner.go` (`go-affected-bincache-*`, `go-affected-linkcache-*`, `go-affected-sharded-bin-*`) onto Tier 1 (`TILLR_EPHEMERAL_DIR` / `os.TempDir()`, spilling conservatively to Tier 2) with warm per-slot reuse.

3. **Step 3 — Unified Warm Detached-Worktree Pool (Tier 1 with Tier-2 Spillover):**
   - Generalize `drain/replay_pool.go` (`f90ed6fe`) into a single shared warm detached-worktree pool used by **every** non-lane checkout: `.replay`, `.rolling` (heavy proof), `.revert`, `.disable`, `fixer_gate`, `fixer_resolve`, `flaky_repair`, `owner_question`, `mechanic-suite`, and read-only/verification workflow nodes (`review`/`verify`/`audit`/`scout`).
   - Slots live in Tier 1 (`tmpfs`) with conservative spillover to Tier 2, are reset in place via `git checkout --detach` + `git reset --hard` + `git clean -ffdx`, and prune cleanly on shutdown.
   - Eliminates 100% of non-lane `git worktree add/remove` churn on btrfs.

4. **Step 4 — Warm Lane Worktree Pool + Preserved Dependency Trees & Shared Caches (Tier 2):**
   - Replace per-item `git worktree add` / `rm -rf` in `drain/stage.go` and `ended_item_lane.go` with a fixed Tier-2 warm pool (`slot-0..slot-N`) for writable build/edit lanes. *(Builder-check call: pool grows lazily up to `ordinary + express + 2` spare when `--lanes` scales up, shrinks excess idle slots on scale-down, and waits for release if all slots are momentarily leased.)*
   - *(Builder-check call — WIP durability across restarts and `blocked`)* Non-active items (`in-queue`, `blocked`, `landed`, `closed`) keep only their git commit pin / branch ref and lightweight metadata; before releasing a slot on `blocked`/`in-queue`, `tillr` snapshots any uncommitted WIP via `preserve` to a git ref. On an unexpected jail crash/restart, because slots live on Tier 2, uncommitted files survive on disk and startup reconciliation runs `preserve` on each dirty slot before returning it to the pool.
   - Reassigning a slot resets it in place via `git checkout --force -B <lane-branch> <base>` + `git reset --hard` + **selective clean** (`git clean -fd` excluding declared `[pool] preserve_paths` in `.tillr.toml`, such as `node_modules`, `.venv`, `target`).
   - Lockfile-hash-gated sync (declared in `.tillr.toml` `[pool]`): only re-run dependency sync commands (`npm ci`, `uv sync`, etc.) when the declared lockfile SHA-256 changes or a preserved directory is missing. **Failure policy (owner-decided):** if sync fails or a preserved directory is corrupted, automatically wipe that slot's `preserve_paths` and retry sync once; if the retry still fails, escalate up the ladder (quarantine/hold the slot and surface the fault).
   - Propagate shared Tier-2 language caches (`GOCACHE`, `GOMODCACHE`, `UV_CACHE_DIR`, `NPM_CONFIG_CACHE`, `PNPM_STORE_DIR`, `CARGO_HOME`, `PIP_CACHE_DIR`) cleanly through `tillr-drain`, `tillr-run`, `tillr-gate`, and Landlock edges. *(Builder-check call: keep `GOCACHE` on the existing read-only + per-invocation overlay model, and expose shared non-Go package caches read-only to Landlocked test runs while writable during slot dependency sync.)*
   - Update `tools/tillr-drain/internal/worktreebudget/budget.go` (`MeasureLaneRoot()` / `dirBytes()`) to skip declared `preserve_paths` (or use `statfs` headroom checks) so GC ticks never recursively `WalkDir` preserved `node_modules`/`.venv`/`target` trees.

5. **Step 5a — On-Disk `pi` Backend & Lane-Shim Reuse + Hot-Store WAL Relief (`TILLR-76` / `ts1`):**
   - Eliminate redundant per-run directory staging/removal and repeated Node.js preflight probes in `tools/tillr-run/pihelper/build_agent_dir.go`, `tools/tillr-run/backends/pi/run-pi`, and `tools/tillr-run/run/lane_shims.go` (`stageShimTree`) by hoisting content-hashed read-only agent/extension/pack and shim dirs into Tier 2 (invalidated automatically by content hash when packs or configs change) and placing `lane-rebase-hooks-*` in Tier 1.
   - Land `tiered-storage-and-event-compaction` (`ts1`) to split high-frequency telemetry off `state.db` onto Tier-2 `telemetry.db`, ending the 358 MB WAL / `SQLITE_BUSY` stalls.
   - Verify host I/O with `@sysadmin` on `TILLR-86`, then widen `dispatch-scope` back to `--all` and ramp lanes back up.

6. **Step 5b (Stacked Follow-Up) — Long-Lived Warm `pi` Process/RPC Pool:**
   - Keep a small pool of already-booted `pi` Node.js processes waiting in RPC/JSON mode (eliminating per-run Node.js startup, extension loading, and thousands of `stat`/`open` syscalls), hand each process a fresh session and `cwd` on run start, and recycle the process cleanly on exit/error or after `N` runs so memory and in-process state never leak.

## 6. Left to the Builder

- Exact Go package/file placement for the shared Tier-1/Tier-2 path resolver and free-space probe (`syscall.Statfs`).
- Exact lockfile stamp file location inside each warm lane slot (e.g. `.tillr-slot-state.json` outside tracked files, excluded from `git status` via `.git/info/exclude`).
- Exact migration path for existing `.tillr/lanes/<item-id>/worktree` directories during rollout (drain/collect existing idle worktrees cleanly on startup without losing unlanded commits pinned in refs).
- Exact `boundary.check` allowlist updates so pooled `slot-N` paths and Tier-1 detached pool paths never trigger false outside-lane violations.
- Unit and integration test structure for each step (`pack-sync-check` and `TestArchitecture` must pass on every step).
