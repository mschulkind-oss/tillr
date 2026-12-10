---
title: "Tiered scratch placement, Tier-1-to-2 spillover config, and settled lane worktree GC — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-10
planning-actions: none
depends-on:
  - tiered-scratch-placement-and-worktree-gc.md
summary: "Surveyed at commit 7c7e2c1995fe: three build slices (tsp1 through tsp3) completing TILLR-86 by adding .tillr.toml [storage] (scratch_dir, ephemeral_dir) in tools/tillr/settings and tools/tillr-gate spillover, routing telemetry.db, warm lane pools, run logs (LoopDir), and detached-pool spillover to Tier 2 across tools/tillr-drain and tools/tillr/watch, and pruning settled terminal lane git worktrees plus stale .git/worktrees entries in dirgc."
---

# Tiered scratch placement, Tier-1-to-2 spillover config, and settled lane worktree GC — implementation plan

**Design:** [`tiered-scratch-placement-and-worktree-gc.md`](./tiered-scratch-placement-and-worktree-gc.md)
**Tree surveyed at:** `7c7e2c1995fe` (2026-12-10)

Decisions [`D-TSP1`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP1)–[`D-TSP5`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP5) are designer's decisions (synthesized from filed request `TILLR-86`, the warm-resource-pooling spec, and code inspection), which the owner may overturn. Tasks `tsp1` through `tsp3` wait on zero open questions.

## Ground truth on HEAD (`7c7e2c1995fe`)

- **`tools/tillr/settings/settings.go`**: defines `Pool` with `ReadPool` / `ParsePool`, and enforces a strict table allowlist in `settings.Read` that does not yet allow `[storage]`.
- **`tools/tillr-gate/internal/storage/storage.go`**: defines `ResolveGateCacheRoot`, `ResolveEphemeralDir`, `ResolveEphemeralDirWithStatus`, and `HasTier1Headroom` (`max(25%, 2 GiB)`), reading only environment variables (`TILLR_EPHEMERAL_DIR`, `TILLR_SCRATCH_DIR`) without consulting `.tillr.toml` `[storage]`.
- **`tools/tillr-drain/internal/detachedpool/pool.go`** and **`tools/tillr-drain/internal/lanepool/warm_pool.go`**: implement `ResolveDetachedRoot`, `HasTier1Headroom`, and `Tier2LanePoolRoot` (`[pool] tier2_dir` > `TILLR_SCRATCH_DIR` > `<laneRoot>/.pool-lanes`), without `[storage] scratch_dir` / `ephemeral_dir` defaults.
- **`tools/tillr-drain/internal/telemetrydb/telemetrydb.go`** (`SiblingPath`) and **`tools/tillr/watch/telemetry_source.go`** (`telemetryDBPath`): hard-code `filepath.Join(filepath.Dir(stateDBPath), "telemetry.db")`, ignoring `TILLR_SCRATCH_DIR` and `[storage] scratch_dir`.
- **`tools/tillr-drain/internal/drainmodel/spans.go`** (`LoopDir`, `RunDir`), **`tools/tillr-drain/internal/worktreebudget/budget.go`** (`MeasureRunLogs`), and **`tools/tillr-drain/internal/dirgc/gc.go`** (`gcLoopRuns`): hard-code `<root>/.tillr/loop`.
- **`tools/tillr-drain/internal/dirgc/gc.go`** (`Run`, `gcLaneRoot`): skips every lane directory whose `modTime` is within `DefaultRetainAge` (`7d`) and invokes `git worktree prune` only when `removedAnyWorktree` is true in that pass.
- **`tools/tillr-drain/architecture_test.go`** (`TestArchitecture`): forbids new domain `.go` files in `tools/tillr-drain/drain/`, limits `*_bridge.go` and `*_aliases.go` wrappers to at most 10 lines, and bounds `struct Loop` field and mutex counts.

## Map and traps

- **Preserve clean `.tillr/` defaults when Tier 2 is unset:** When neither `TILLR_SCRATCH_DIR` nor `[storage] scratch_dir` is set, every artifact path (`telemetry.db`, warm lane pool, `LoopDir`, and gate caches) must resolve identically to today's `.tillr/` / `<gitCommonDir>/tillr-gate` paths so existing tests and unconfigured repositories experience zero behavior change.
- **Keep writer and reader paths in lockstep:** `tools/tillr/watch/telemetry_source.go` (`telemetryDBPath`) and `tools/tillr-drain/internal/telemetrydb` (`SiblingPath` / `AppendSample`) must derive the exact same `<tier2-root>/<repo-scope>/telemetry.db` path from `stateDBPath` (`filepath.Dir(filepath.Dir(stateDBPath))` when under `<root>/.tillr/state.db`) so `tillr-watch` reads what `tillr-drain` writes without new CLI flags.
- **Anti-goal invariant:** Tier 2 never spills downward to Tier 1, and writable in-progress lane worktrees never use Tier 1.
- **Protect active, pool, symlinked, and dirty worktrees in `dirgc`:** Inside `RetainAge`, `gcLaneRoot` may remove only `<laneDir>/worktree` when the lane belongs to a terminal item (`snap.terminalItems[name]`), is not active or a pool lane, `<laneDir>/worktree` is a real directory (not a symlink to a warm-pool slot), and `isWorktreeDirty` reports clean; the parent lane directory and its non-worktree metadata/scratch remain until `RetainAge` expires.
- **`TestArchitecture` in `tools/tillr-drain`:** Do not add a new domain `.go` file in `tools/tillr-drain/drain/` (place new domain helpers under `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` / `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.
- **Formatting and pack mirror:** Stage new files (`git add`), run `just format`, and run `just pack-sync` before committing whenever `tools/tillr*` changes, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task tsp1: Add `.tillr.toml` `[storage]` settings and wire `[storage]` defaults into `tools/tillr-gate` spillover and cache resolution

Implement [`D-TSP1`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP1), [`D-TSP2`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP2), and the gate half of [`D-TSP4`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP4) ([Section 2.1](./tiered-scratch-placement-and-worktree-gc.md#21-tillrtoml-storage-schema-and-validation-d-tsp1), [Section 2.2](./tiered-scratch-placement-and-worktree-gc.md#22-precedence-and-tier-2-placement-d-tsp2-d-tsp3), and [Section 2.3](./tiered-scratch-placement-and-worktree-gc.md#23-one-way-tier-1---tier-2-spillover-d-tsp4)):

1. In [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), add `type Storage struct { ScratchDir string; EphemeralDir string }` and `Storage Storage` on `settings.Settings`, allow `"storage"` in `settings.Read`'s strict table allowlist via `parseStorage(path, values)`, and export `settings.ReadStorage(root string) (Storage, error)` and `settings.ParseStorage(path string, raw []byte) (Storage, error)` mirroring `ReadPool` / `ParsePool` (strictly rejecting unknown keys, non-table `[storage]`, non-string values, and NUL bytes; trimming whitespace).
2. In [`tools/tillr-gate/internal/storage/storage.go`](../../tools/tillr-gate/internal/storage/storage.go) and its callers (`tools/tillr-gate/memory.go`, `tools/tillr-gate/tree_check.go`, `tools/tillr-gate/internal/testverdicts/store.go`, `tools/tillr-gate/shards/`, `tools/tillr-gate/goaffected/`), honor `env > [storage] > default` precedence by loading `[storage]` via `settings.ReadStorage` when `TILLR_EPHEMERAL_DIR` or `TILLR_SCRATCH_DIR` is unset, preserving one-way `Tier 1 -> Tier 2` spillover at `max(25%, 2 GiB)` and existing defaults when unset.
3. Add targeted unit tests in [`tools/tillr/settings/settings_test.go`](../../tools/tillr/settings/settings_test.go) and [`tools/tillr-gate/internal/storage/storage_test.go`](../../tools/tillr-gate/internal/storage/storage_test.go) covering `[storage]` parsing/validation, `env > [storage] > default` precedence, and `max(25%, 2 GiB)` one-way spillover.

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./settings -run 'Test.*Storage' && go -C tools/tillr-gate test -timeout 60s ./internal/storage && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `settings.Read`, `settings.ReadStorage`, and `settings.ParseStorage` in `tools/tillr/settings/settings.go` parse `[storage]` (`scratch_dir`, `ephemeral_dir`), default cleanly to empty strings when absent, and reject unknown keys, non-table values, non-string values, and NUL bytes.
  - **c2:** `tools/tillr-gate/internal/storage` (`ResolveGateCacheRoot`, `ResolveEphemeralDir`, `ResolveEphemeralDirWithStatus`) honors `TILLR_EPHEMERAL_DIR > [storage] ephemeral_dir > os.TempDir()` and `TILLR_SCRATCH_DIR > [storage] scratch_dir > fallback`, keeping checkouts on Tier 1 when free space is at or above `max(25%, 2 GiB)` and spilling one-way to Tier 2 when either threshold is breached.
  - **c3:** Unit tests in `tools/tillr/settings/settings_test.go` and `tools/tillr-gate/internal/storage/storage_test.go`, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` pass cleanly.

### Task tsp2: Route `telemetry.db`, warm lane pools, run logs (`LoopDir`), and detached-pool spillover to Tier 2 across `tools/tillr-drain` and `tools/tillr/watch`

Implement [`D-TSP2`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP2), [`D-TSP3`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP3), and the drain half of [`D-TSP4`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP4) ([Section 2.2](./tiered-scratch-placement-and-worktree-gc.md#22-precedence-and-tier-2-placement-d-tsp2-d-tsp3) and [Section 2.3](./tiered-scratch-placement-and-worktree-gc.md#23-one-way-tier-1---tier-2-spillover-d-tsp4)), keeping `tools/tillr-drain` `TestArchitecture` green (no new domain `.go` file in `tools/tillr-drain/drain/`, `*_bridge.go` / `*_aliases.go` wrappers at most 10 lines, and `struct Loop` within its field and mutex ceilings):

1. Wire `[storage] ephemeral_dir` and `[storage] scratch_dir` defaults (when env vars are unset) into [`tools/tillr-drain/internal/detachedpool/pool.go`](../../tools/tillr-drain/internal/detachedpool/pool.go) (`ResolveDetachedRoot`, `Tier2LanePoolRoot`) and [`tools/tillr-drain/internal/lanepool/warm_pool.go`](../../tools/tillr-drain/internal/lanepool/warm_pool.go), preserving `[pool] tier2_dir > TILLR_SCRATCH_DIR > [storage] scratch_dir > <laneRoot>/.pool-lanes` for warm lane pools and never placing in-progress lane work on Tier 1.
2. Update [`tools/tillr-drain/internal/telemetrydb/telemetrydb.go`](../../tools/tillr-drain/internal/telemetrydb/telemetrydb.go) and [`tools/tillr/watch/telemetry_source.go`](../../tools/tillr/watch/telemetry_source.go) to resolve `<tier2-root>/<repo-scope>/telemetry.db` when Tier 2 is configured (`TILLR_SCRATCH_DIR` > `[storage] scratch_dir`, deriving repo root from `filepath.Dir(filepath.Dir(stateDBPath))` when under `<root>/.tillr/state.db`) and fall back to `filepath.Join(filepath.Dir(stateDBPath), "telemetry.db")` when unset so `tillr-drain` writers and `tillr-watch` readers always agree.
3. Update [`tools/tillr-drain/internal/drainmodel/spans.go`](../../tools/tillr-drain/internal/drainmodel/spans.go) (`LoopDir`, `RunDir`), [`tools/tillr-drain/internal/worktreebudget/budget.go`](../../tools/tillr-drain/internal/worktreebudget/budget.go) (`MeasureRunLogs`), and callers in `tools/tillr-drain/drain/` to resolve `<tier2-root>/<repo-scope>/loop` when Tier 2 is configured and `<root>/.tillr/loop` when unset.
4. Add unit tests covering Tier-2 resolution (`TILLR_SCRATCH_DIR` > `[storage] scratch_dir` > `.tillr/` default) for `telemetry.db` (writer and `watch` reader agreement), warm lane pool, run logs (`LoopDir` / `RunDir`), and detached-pool one-way `Tier 1 -> Tier 2` spillover (`max(25%, 2 GiB)`).

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** tsp1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./internal/detachedpool ./internal/lanepool ./internal/telemetrydb ./internal/drainmodel ./internal/worktreebudget && go -C tools/tillr test -timeout 60s ./watch -run 'Test.*Telemetry' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `detachedpool.ResolveDetachedRoot` and `detachedpool.Tier2LanePoolRoot` / `lanepool.WarmPool` honor `env > [storage] > default` (and `[pool] tier2_dir > TILLR_SCRATCH_DIR > [storage] scratch_dir > <laneRoot>/.pool-lanes` for warm pools), keeping one-way `Tier 1 -> Tier 2` spillover at `max(25%, 2 GiB)` and never placing in-progress lane work on Tier 1.
  - **c2:** `telemetrydb` and `tools/tillr/watch/telemetry_source.go` resolve `<tier2-root>/<repo-scope>/telemetry.db` when `TILLR_SCRATCH_DIR` or `[storage] scratch_dir` is set and sibling `telemetry.db` beside `state.db` when unset, with writer and reader agreeing on the exact path.
  - **c3:** `drainmodel.LoopDir` / `RunDir` and `worktreebudget.MeasureRunLogs` resolve `<tier2-root>/<repo-scope>/loop` when Tier 2 is configured and `<root>/.tillr/loop` when unset, with per-repo `<repo-scope>` isolation preventing cross-repo collisions.
  - **c4:** Targeted unit tests, `TestArchitecture`, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` pass cleanly.

### Task tsp3: Prune settled terminal lane git worktrees inside `RetainAge`, run unconditional `git worktree prune`, and pass resolved `LoopDir` into `dirgc.Run`

Implement [`D-TSP5`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP5) ([Section 2.4](./tiered-scratch-placement-and-worktree-gc.md#24-settledidle-lane-git-worktree-gc-d-tsp5)), keeping `tools/tillr-drain` `TestArchitecture` green (no new domain `.go` file in `tools/tillr-drain/drain/`, `*_bridge.go` / `*_aliases.go` wrappers at most 10 lines, and `struct Loop` within its field and mutex ceilings):

1. In [`tools/tillr-drain/internal/dirgc/gc.go`](../../tools/tillr-drain/internal/dirgc/gc.go) (`gcLaneRoot`), when a non-active, non-pool lane directory belongs to a terminal item (`snap.terminalItems[name]`) and its `modTime` is still within `RetainAge` (`modTime.After(cutoff)`), preserve the lane directory and its non-worktree metadata/scratch until `RetainAge` expires, but if `<laneDir>/worktree` is a real directory (not a symlink) and `isWorktreeDirty` reports clean, remove `<laneDir>/worktree` via `git worktree remove --force` and record it in `Report.PrunedLanes` with reason `"settled-terminal-worktree"`. Never touch dirty worktrees, active lanes, active items, pool lanes, or symlinked warm-pool slots.
2. In [`tools/tillr-drain/internal/dirgc/gc.go`](../../tools/tillr-drain/internal/dirgc/gc.go) (`Run`), execute `git worktree prune` at the end of every non-dry-run pass (not only when `removedAnyWorktree` is true in that pass) so stale administrative entries under `.git/worktrees/*` are always reaped.
3. Add an optional `LoopDir string` field to `dirgc.Options` (defaulting to `drainmodel.LoopDir(root)` when empty), use it in `gcLoopRuns`, and pass the resolved `LoopDir` from [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go) so Tier-2 run logs are garbage-collected consistently.
4. Add unit tests in [`tools/tillr-drain/internal/dirgc/gc_test.go`](../../tools/tillr-drain/internal/dirgc/gc_test.go) verifying settled terminal clean worktree removal inside `RetainAge` (preserving lane metadata), dirty/active/symlink worktree protection, unconditional `git worktree prune` reaping stale `.git/worktrees` entries when no lane directory expired, and explicit Tier-2 `LoopDir` pruning.

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** tsp2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./internal/dirgc && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `dirgc.Run` removes `<laneDir>/worktree` via `git worktree remove --force` for clean settled terminal items even when `modTime` is within `RetainAge`, recording reason `"settled-terminal-worktree"` in `Report.PrunedLanes` while keeping non-worktree lane metadata/scratch intact until `RetainAge` expires.
  - **c2:** Dirty worktrees, active lanes, active items, pool lanes, and symlinked warm-pool slots are never removed or modified by `dirgc.Run`.
  - **c3:** Non-dry-run `dirgc.Run` always invokes `git worktree prune` so stale `.git/worktrees/*` entries are reaped even when no lane directory expired in the pass, and `dirgc.Options.LoopDir` enables `gcLoopRuns` to prune expired terminal `run-*` directories in Tier 2.
  - **c4:** Unit tests in `tools/tillr-drain/internal/dirgc/gc_test.go`, `TestArchitecture`, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` pass cleanly.
