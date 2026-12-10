---
title: "Tiered scratch placement, Tier-1-to-2 spillover config, and settled lane worktree GC"
status: accepted
stage: DECIDED
stage-since: 2026-12-10
updated: 2026-12-10
tags:
  - tillr
  - storage
  - scratch
  - worktrees
  - drain
  - gate
  - design
summary: "Completes TILLR-86 three-tier filesystem placement by adding [storage] (scratch_dir, ephemeral_dir) to .tillr.toml parsed by settings.Read and settings.ReadStorage, routing telemetry.db, warm pools, and run logs to Tier 2 when configured (with clean .tillr/ defaults when unset), wiring [storage] defaults into Tier-1-to-2 spillover in tillr-drain and tillr-gate, and ensuring dirgc prunes settled terminal lane git worktrees and stale .git/worktrees metadata without waiting for the 7-day lane retention window."
depends-on:
  - tiered-storage-and-event-compaction.md
  - worktree-budget-largest-eviction.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Tiered scratch placement, Tier-1-to-2 spillover config, and settled lane worktree GC

**Status:** 2026-12-10. Decided; partial implementation exists on `HEAD` (`d4a152bcd7ae`) and the remaining configuration, Tier-2 placement, and `dirgc` gaps are specified here for the `build` seat. Decisions [`D-TSP1`](#D-TSP1) through [`D-TSP5`](#D-TSP5) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from filed request `TILLR-86`, the warm-resource-pooling spec, and code inspection), not owner rulings; the owner may overturn any of them.

> **In short.** Environment-driven Tier-1 (`TILLR_EPHEMERAL_DIR`) and Tier-2 (`TILLR_SCRATCH_DIR`) spillover for detached checkouts and gate scratch, warm lane worktree pooling (`[pool] tier2_dir`), and basic `dirgc` / `collectIdleWorktrees` worktree removal are already built on `HEAD`. What remains for `TILLR-86` is adding `.tillr.toml` `[storage]` (`scratch_dir`, `ephemeral_dir`) support in `tools/tillr/settings`, placing `telemetry.db` and run logs in Tier 2 when configured (while defaulting cleanly to `.tillr/` when unset), wiring `[storage]` defaults into `tools/tillr-drain` and `tools/tillr-gate` spillover resolvers, and ensuring `dirgc` prunes settled terminal lane git worktrees and runs `git worktree prune` so `.git/worktrees` stays bounded.

**Why it matters.** Without `.tillr.toml` `[storage]` support and Tier-2 placement for `telemetry.db` and run logs, repositories cannot declare Tier-1/Tier-2 roots in versioned config and high-churn telemetry and per-run logs remain on Tier-3 workspace storage. Separately, because `dirgc.gcLaneRoot` currently skips every lane directory newer than `DefaultRetainAge` (`7d`) and only invokes `git worktree prune` when that pass removed a worktree, settled terminal lane git worktrees can accumulate in `.git/worktrees` across hundreds of completed items inside the 7-day retention window.

**The shape.** Add a `Storage` table (`[storage]` with `scratch_dir` and `ephemeral_dir`) to `tools/tillr/settings/settings.go`, wire `env > [storage] > default` precedence into `tools/tillr-drain` (`detachedpool`, `lanepool`, `telemetrydb`, run-log `LoopDir`, `dirgc`, `worktreebudget`) and `tools/tillr-gate` (`internal/storage`) plus read-side `tools/tillr/watch/telemetry_source.go`, and extend `dirgc.Run` so settled terminal lane git worktrees are removed promptly and stale `.git/worktrees` entries are pruned even when no lane directory expired in the same pass.

**Cost.** One new optional `.tillr.toml` table (`[storage]`) with strict key validation, one shared Tier-2 path resolution contract across `tillr-drain`, `tillr-gate`, and `tillr/watch`, and zero changes to `state.db` schema or `tillr-land` plumbing. When neither `TILLR_SCRATCH_DIR` nor `[storage] scratch_dir` is set, every path resolves identically to today's `.tillr/` layout.

**Start at [Section 2](#2-configuration-tier-2-placement-and-spillover-contract)** — the `[storage]` schema, precedence rules, Tier-2 placement targets, and `dirgc` worktree pruning contract.

**Needs your ruling:** None. Three-tier filesystem placement, conservative `max(25%, 2 GiB)` one-way `Tier 1 -> Tier 2` spillover, and never placing in-progress lane work on Tier 1 are already settled in [Warm Resource Pooling, 3-Tier Storage Placement, and Zero-Churn Execution](../superpowers/specs/2026-12-09-warm-resource-pooling-and-zero-churn-design.md#3-storage-tiers-and-conservative-spillover-rules) and implemented in part on `HEAD`; the remaining config keys, precedence order, per-repo Tier-2 subdirectories, and `dirgc` pruning behavior follow standing rulings and standard engineering practice under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents). Designer's decisions [`D-TSP1`](#D-TSP1)–[`D-TSP5`](#D-TSP5) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./tiered-scratch-placement-and-worktree-gc-plan.md) (`tsp1`–`tsp3` implementation slices), [Warm Resource Pooling, 3-Tier Storage Placement, and Zero-Churn Execution](../superpowers/specs/2026-12-09-warm-resource-pooling-and-zero-churn-design.md#3-storage-tiers-and-conservative-spillover-rules) (filesystem 3-tier topology and spillover), [Tiered storage and semantic event compaction](./tiered-storage-and-event-compaction.md#3-three-tier-storage-topology) (SQLite database tiering for `state.db`, `telemetry.db`, and `history.db`), and [Worktree budget largest-first eviction](./worktree-budget-largest-eviction.md#2-overshoot-eviction-and-protection-contract) (`D-WBE1`–`D-WBE4`).

---

## 1. Ground truth on HEAD (`d4a152bcd7ae`)

The filed `TILLR-86` request cites [`docs/design/tiered-storage-and-event-compaction.md`](./tiered-storage-and-event-compaction.md) for filesystem 3-tier placement. That document defines the 3-tier **SQLite database** split (`state.db`, `telemetry.db`, `history.db` + `.tillr/archive/`); the 3-tier **filesystem** placement and spillover rules (`TILLR_EPHEMERAL_DIR`, `TILLR_SCRATCH_DIR`, `max(25%, 2 GiB)`) live in [`docs/superpowers/specs/2026-12-09-warm-resource-pooling-and-zero-churn-design.md`](../superpowers/specs/2026-12-09-warm-resource-pooling-and-zero-churn-design.md#3-storage-tiers-and-conservative-spillover-rules).

Inspecting `HEAD` (`d4a152bcd7ae`) shows what is already built and what remains:

1. **Already built — environment-driven Tier-1/Tier-2 spillover and warm lane pool placement:**
   - `tools/tillr-drain/internal/detachedpool/pool.go` defines `EphemeralDirEnv` (`TILLR_EPHEMERAL_DIR`), `ScratchDirEnv` (`TILLR_SCRATCH_DIR`), `Tier1MinFreeBytesEnv`, `Tier1MinFreePctEnv`, `DefaultTier1MinFreeBytes` (`2 << 30`), `DefaultTier1MinFreePct` (`25`), `HasTier1Headroom`, `ResolveDetachedRoot` (one-way `Tier 1 -> Tier 2` spillover), and `Tier2LanePoolRoot` (`[pool] tier2_dir` > `TILLR_SCRATCH_DIR` > `<laneRoot>/.pool-lanes`).
   - `tools/tillr-drain/internal/lanepool/warm_pool.go` places warm lane worktree slots on Tier 2 via `WarmPool.Tier2Root()` (never on Tier 1).
   - `tools/tillr-gate/internal/storage/storage.go` defines `ResolveGateCacheRoot`, `ResolveEphemeralDir`, `ResolveEphemeralDirWithStatus`, and `HasTier1Headroom` with the same `max(25%, 2 GiB)` `statfs` floor, reading only environment variables.
2. **Missing — `.tillr.toml` `[storage]` table:**
   - `tools/tillr/settings/settings.go` (`settings.Read`) enforces a strict 24-table allowlist and rejects `[storage]`. Only `[pool] tier2_dir` (`settings.Pool.Tier2Dir`, read by `settings.Read` and `settings.ReadPool`) exists today.
3. **Missing — Tier-2 placement for `telemetry.db` and run logs:**
   - `tools/tillr-drain/internal/telemetrydb/telemetrydb.go` (`SiblingPath`) and `tools/tillr/watch/telemetry_source.go` (`telemetryDBPath`) both hard-code `filepath.Join(filepath.Dir(stateDBPath), "telemetry.db")`, ignoring `TILLR_SCRATCH_DIR` and `[storage] scratch_dir`.
   - `tools/tillr-drain/internal/drainmodel/spans.go` (`LoopDir`, `RunDir`) hard-codes `<root>/.tillr/loop/<run-id>`, and `tools/tillr-drain/internal/worktreebudget/budget.go` (`MeasureRunLogs`) and `tools/tillr-drain/internal/dirgc/gc.go` (`gcLoopRuns`) read that fixed location.
4. **Partial — idle/settled lane git worktree GC:**
   - `tools/tillr-drain/drain/worktree_collect.go` (`collectIdleWorktrees`) collects idle worktrees on budget overshoot and startup sweep, calling `git worktree remove --force` and `git worktree prune`.
   - `tools/tillr-drain/internal/dirgc/gc.go` (`dirgc.Run` -> `gcLaneRoot`) removes clean terminal lane worktrees via `git worktree remove --force` and runs `git worktree prune`, **but** skips any lane whose `modTime` is within `DefaultRetainAge` (`7d`) and only calls `git worktree prune` when `removedAnyWorktree` is true in that pass.

---

## 2. Configuration, Tier-2 placement, and spillover contract

### 2.1 `.tillr.toml` `[storage]` schema and validation (`D-TSP1`)

Add a `Storage` struct to `tools/tillr/settings/settings.go` and include `Storage Storage` on `settings.Settings`:

```go
// Storage configures optional Tier-1 ephemeral and Tier-2 local scratch roots
// ([storage] in .tillr.toml).
type Storage struct {
    ScratchDir   string
    EphemeralDir string
}
```

- Allow `"storage"` in `settings.Read`'s strict table allowlist and dispatch to `parseStorage(path, values)`.
- Add targeted `settings.ReadStorage(root string) (Storage, error)` and `settings.ParseStorage(path string, raw []byte) (Storage, error)` mirroring `settings.ReadPool` / `settings.ParsePool` so lightweight callers (such as `tools/tillr-gate`) can read `[storage]` without parsing unrelated tables.
- Validation rules (matching `pool.tier2_dir`):
  - Known keys are `scratch_dir` and `ephemeral_dir`. Unknown keys or non-table `[storage]` values return a clear parse error from `settings.Read` and `settings.ReadStorage` / `settings.ParseStorage`.
  - Both keys require a string value without NUL bytes (`\x00`), trimmed with `strings.TrimSpace`. Absolute paths are accepted; relative paths resolve against the repository root when used. Empty strings mean unset.

### 2.2 Precedence and Tier-2 placement (`D-TSP2`, `D-TSP3`)

Precedence is strictly **environment override > `.tillr.toml` `[storage]` > existing default**, so operator/jail environment variables override repository config without mutating tracked files, and unconfigured repositories keep their exact existing `.tillr/` paths:

- **Tier-2 scratch root (`effectiveScratchDir`):** `TILLR_SCRATCH_DIR` env > `[storage] scratch_dir` > `""` (unset).
- **Tier-1 ephemeral root (`effectiveEphemeralDir`):** `TILLR_EPHEMERAL_DIR` env > `[storage] ephemeral_dir` > `os.TempDir()` (or `<os.TempDir()>/tillr-ephemeral` in `detachedpool`).
- **Warm lane worktree pool (`lanepool.WarmPool` / `detachedpool.Tier2LanePoolRoot`):** explicit `[pool] tier2_dir` > `TILLR_SCRATCH_DIR` env > `[storage] scratch_dir` > `<laneRoot>/.pool-lanes`. In-progress lane work is never placed on Tier 1.

When an effective Tier-2 scratch root is configured, per-repository artifacts are isolated under `<tier2-root>/<repo-scope>/` (using the existing `<sanitized-repo-base>-<sha256[:8]>` scope slug so multiple repositories sharing one `TILLR_SCRATCH_DIR` never collide):

| Artifact | When Tier 2 is configured | When Tier 2 is unset (default) | Readers & writers that must agree |
| :--- | :--- | :--- | :--- |
| **Warm lane worktree pool** | `<pool-tier2>/<repo-scope>/lanes` (existing `Tier2LanePoolRoot` with `[storage] scratch_dir` fallback) | `<laneRoot>/.pool-lanes` | `tools/tillr-drain/internal/lanepool`, `detachedpool` |
| **`telemetry.db`** | `<tier2-root>/<repo-scope>/telemetry.db` | `filepath.Join(filepath.Dir(stateDBPath), "telemetry.db")` (`telemetrydb.SiblingPath`) | `tools/tillr-drain/internal/telemetrydb`, `tools/tillr/watch/telemetry_source.go` (and any `telemetrydb.OpenRead` caller) |
| **Run logs (`loop` dir)** | `<tier2-root>/<repo-scope>/loop` (`<loop-dir>/<run-id>/...`) | `<root>/.tillr/loop` (`drainmodel.LoopDir`) | `tools/tillr-drain/internal/drainmodel`, `tools/tillr-drain/drain`, `tools/tillr-drain/internal/dirgc`, `tools/tillr-drain/internal/worktreebudget` |
| **Gate rebuildable caches** | `<tier2-root>/tillr-gate-cache/<slug>/tillr-gate` (existing `ResolveGateCacheRoot` extended to accept `[storage] scratch_dir` fallback) | `<gitCommonDir>/tillr-gate` | `tools/tillr-gate/internal/storage` |

For `telemetry.db` readers (`tools/tillr/watch/telemetry_source.go`): resolve using the same `TILLR_SCRATCH_DIR` > `[storage] scratch_dir` > sibling-of-`state.db` rule (deriving repo root from `filepath.Dir(filepath.Dir(stateDBPath))` when `stateDBPath` is under `<root>/.tillr/state.db`), so `tillr-watch` reads the exact file `tillr-drain` writes without requiring callers to pass new flags.

### 2.3 One-way `Tier 1 -> Tier 2` spillover (`D-TSP4`)

Preserve the existing conservative `statfs` headroom check (`max(25%, 2 GiB)`, overridable via `TILLR_TIER1_MIN_FREE_BYTES` and `TILLR_TIER1_MIN_FREE_PCT`) and wire `[storage]` defaults into both spillover resolvers:

- **`tools/tillr-drain/internal/detachedpool/pool.go`:** pass configured `[storage] ephemeral_dir` and `[storage] scratch_dir` (when env vars are unset) into `ResolveDetachedRoot` so ephemeral detached checkouts (replay, rolling, heavy, defect probe) start in Tier 1 and spill one-way to Tier 2 (`<tier2-root>/<repo-scope>/detached`, falling back to `<laneRoot>/.pool-detached`) whenever `HasTier1Headroom` is false.
- **`tools/tillr-gate/internal/storage/storage.go`:** add config-aware helpers (or load `[storage]` via `settings.ReadStorage` from the worktree/repo root when env vars are unset) so `ResolveEphemeralDirWithStatus` and `ResolveGateCacheRoot` honor `[storage] ephemeral_dir` and `[storage] scratch_dir` with the same `env > [storage] > default` precedence and one-way `Tier 1 -> Tier 2` spillover.
- **Anti-goal invariant:** Tier 2 never spills downward to Tier 1, and writable in-progress lane worktrees never use Tier 1.

### 2.4 Settled/idle lane git worktree GC (`D-TSP5`)

Close the two remaining `.git/worktrees` growth paths in `tools/tillr-drain/internal/dirgc/gc.go` while keeping active lanes, active items, pool lanes, symlinked warm-pool slots, and dirty worktrees strictly protected:

1. **Immediate clean worktree deregistration for settled terminal items inside the retention window:** In `gcLaneRoot`, when a non-active, non-pool lane directory belongs to a terminal item (`snap.terminalItems[name]`) and its `modTime` is still within `RetainAge` (`modTime.After(cutoff)`), keep the lane directory's non-worktree metadata/scratch until `RetainAge` expires, **but** if `<laneDir>/worktree` is a real directory (not a symlink) and `isWorktreeDirty` reports clean, remove `<laneDir>/worktree` via `git worktree remove --force` (recording the pruned worktree in `Report.PrunedLanes` with reason `"settled-terminal-worktree"`). Dirty worktrees, active lanes, active items, and symlinked warm-pool slots are never touched.
2. **Unconditional non-dry-run `git worktree prune` during `dirgc.Run`:** Run `git worktree prune` at the end of every non-dry-run `dirgc.Run` pass (not only when `removedAnyWorktree` is true in that pass) so stale administrative entries under `.git/worktrees/*` left behind by earlier collections or manual cleanup are always reaped.
3. **Loop run-log GC alignment:** Allow `dirgc.Options` to accept an explicit `LoopDir` (defaulting to `drainmodel.LoopDir(root)` when empty) so `gcLoopRuns` prunes expired terminal `run-*` directories in Tier 2 when run logs are placed in Tier 2.

---

## 3. Verification and testing expectations

The build seat must add targeted unit tests covering:

1. **`tools/tillr/settings/`:** `[storage]` parsing via `settings.Read`, `settings.ReadStorage`, and `settings.ParseStorage` (valid `scratch_dir` / `ephemeral_dir`, absent table defaults to empty, unknown keys rejected, non-string and NUL-byte values rejected).
2. **Tier-2 resolution (`tools/tillr-drain` and `tools/tillr/watch`):** `TILLR_SCRATCH_DIR` > `[storage] scratch_dir` > default `.tillr/` fallback for `telemetry.db` (writer and `watch` reader agree), warm pool (`[pool] tier2_dir` > `TILLR_SCRATCH_DIR` > `[storage] scratch_dir` > `.pool-lanes`), and run logs (`LoopDir` / `RunDir`).
3. **One-way `Tier 1 -> Tier 2` spillover (`tools/tillr-drain/internal/detachedpool` and `tools/tillr-gate/internal/storage`):** stays on Tier 1 when free space is at or above `max(25%, 2 GiB)`, spills to Tier 2 when either the `25%` or `2 GiB` floor is breached, respects `env > [storage]` precedence, and never places lane work on Tier 1.
4. **Settled/idle lane worktree pruning (`tools/tillr-drain/internal/dirgc`):** clean worktree of a settled terminal item is removed via `git worktree remove --force` even inside `RetainAge` while preserving lane metadata; dirty worktrees and active items are skipped; stale `.git/worktrees` entries are pruned by `git worktree prune` even when no lane directory expired in the pass; `TestArchitecture` stays green under `tools/tillr-drain`.

---

## 4. Decision Ledger

| ID | Decision | Authority & Date | Rationale | Alternatives Rejected |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TSP1"></a>`D-TSP1` | **Add `[storage]` (`scratch_dir`, `ephemeral_dir`) to `settings.Settings`, accepted by `settings.Read` and targeted `settings.ReadStorage` / `settings.ParseStorage`, with strict unknown-key and non-string/NUL-byte refusal.** | Designer (from filed `TILLR-86` request), 2026-12-10 | Matches `settings.Pool` (`ReadPool`/`ParsePool`) strict parsing conventions in `tools/tillr/settings/settings.go` and lets `tillr-gate` read `[storage]` without parsing unrelated tables. | Adding a separate TOML parser in `tillr-gate` (duplicates parsing rules and drifts from `settings.Read`). |
| <a id="D-TSP2"></a>`D-TSP2` | **Enforce `TILLR_SCRATCH_DIR` > `[storage] scratch_dir` > `.tillr/` default for general Tier-2 placement (`[pool] tier2_dir` > `TILLR_SCRATCH_DIR` > `[storage] scratch_dir` > `.pool-lanes` for warm lane pools), and `TILLR_EPHEMERAL_DIR` > `[storage] ephemeral_dir` > `os.TempDir()` for Tier 1.** | Designer (from filed `TILLR-86` request), 2026-12-10 | Lets host/jail environment override repo config cleanly, preserves existing `[pool] tier2_dir` specificity, and keeps unconfigured repos on identical `.tillr/` defaults. | Letting `.tillr.toml` override `TILLR_SCRATCH_DIR` (breaks per-host jail mount placement when a repo is checked out on different machines). |
| <a id="D-TSP3"></a>`D-TSP3` | **Isolate per-repo Tier-2 artifacts under `<tier2-root>/<repo-scope>/` for `telemetry.db`, warm pools, and `loop/` run logs, updating both writers (`tillr-drain`) and readers (`tillr/watch`, `dirgc`, `worktreebudget`) to share the same resolution rule.** | Designer (from filed `TILLR-86` request), 2026-12-10 | Multiple repositories sharing one `TILLR_SCRATCH_DIR` mount cannot collide, and `tillr-watch` / `dirgc` / `worktreebudget` stay consistent with `tillr-drain` without extra CLI flags. | Placing `telemetry.db` directly at `<tier2-root>/telemetry.db` (collides across repositories sharing one scratch mount). |
| <a id="D-TSP4"></a>`D-TSP4` | **Wire `[storage] ephemeral_dir` and `[storage] scratch_dir` defaults into the existing `max(25%, 2 GiB)` one-way `Tier 1 -> Tier 2` spillover resolvers in `tools/tillr-drain/internal/detachedpool` and `tools/tillr-gate/internal/storage`, keeping in-progress lane work off Tier 1.** | Designer (from filed `TILLR-86` request and warm-resource-pooling spec), 2026-12-10 | Reuses the already-tested `statfs` headroom logic on `HEAD` rather than building a second spillover implementation, while honoring `.tillr.toml` `[storage]` when env vars are unset. | Rewriting spillover in a new package (unnecessary duplication and churn). |
| <a id="D-TSP5"></a>`D-TSP5` | **Prune clean git worktrees of settled terminal items inside `dirgc.gcLaneRoot` even within `RetainAge` (keeping lane metadata until `RetainAge` expires), run `git worktree prune` on every non-dry-run `dirgc.Run` pass, and pass the resolved `LoopDir` into `dirgc.Options`.** | Designer (from filed `TILLR-86` request), 2026-12-10 | Prevents `.git/worktrees` from growing across hundreds of completed items during the 7-day retention window while preserving recent lane logs/scratch and protecting active, pool, symlinked, and dirty worktrees. | Lowering `DefaultRetainAge` globally (prematurely deletes recent terminal lane logs needed for debugging). |
