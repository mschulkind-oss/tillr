---
title: "Constant-time critical paths across tillr: eliminating history-scaled queries, walks, and folds"
status: accepted
stage: BUILT
updated: 2026-12-25
tags: [design, performance, complexity, sqlite, drain, view, watch, land, gate]
summary: "Built algorithmic-complexity architecture for tillr's scheduling, reconciliation, watch, landing, filesystem, and Observatory paths, with fast EXPLAIN QUERY PLAN guards and a heavy 100-versus-100,000 scale-invariance suite."
next: "Keep the Principle Zero query registry and scale guard current as critical paths evolve."
vantage:
  status-chip: true
---

# Constant-time critical paths across `tillr`: eliminating history-scaled queries, walks, and folds

**Status:** 2026-12-24. Built. Tasks `ct0` through `ct6` are complete: the migrated critical paths use active-set projections and indexes, bounded filesystem and Git walks, keyset archive pages, and the fast query-plan plus heavy scale-invariance guards. The audit was originally refreshed against commit `bc43aaf041a8`; implementation ownership was re-surveyed at `91e69daa9f8993ab85c4a6c8056c3f832db6d0e8`, confirmed at `ce3e85189473323ec1e0b05d5e91c3fd1a70ec57`, and reconciled for `state.db` projection package ownership at `b56b8f21b53d` (following the initial `c69af0f8` audit). On 2026-12-25 [`D-CT3`](#D-CT3) changed how the scale guard samples wall time; the ledger's Built column says whether that change has shipped. Later the same day [`D-CT4`](#D-CT4) recorded planner reads that still grow with history and that the scale guard does not cover; [Section 3.7](#37-end-of-pass-readiness-refresh) names them and how each is bounded. [`D-CT5`](#D-CT5), from a second request that day, limits the loop's extra readiness plan to an idle loop.

> **In short.** `tillr`'s critical paths now use active work or recent deltas instead of total repository history. Incremental projections, cursor-based reads, covering and partial indexes, Tier-2 telemetry, active-set directory indexes, keyset-paginated [Observatory](../reference/observatory-redesign.md) (`tillr-view`) archives, and bounded Git walks make runtime independent of store age; mechanical `EXPLAIN QUERY PLAN` and synthetic `100k`-row scale-invariance tests prevent regressions from landing again.

**Why it matters.** A store that runs fast on day one slows down linearly or quadratically as items land, events pile up into the millions, and `.tillr/lanes/` accumulates thousands of historical directories, burning CPU, holding SQLite read snapshots open during checkpoints, and starving the drain loop.

**The shape.** Five mechanisms across SQLite, the filesystem, and Git - incremental materialized projections, `O(delta)` cursor readers, covering/partial indexes with Tier-2 telemetry isolation, active-set lane directory indexing with single-pass `/proc` snapshots, and bounded Git revision walks - plus keyset-paginated Observatory archives, all pinned by Principle Zero regression guards.

**Cost.** Adds schema migrations (partial/covering indexes, projection tables, and `lane_dirs`), a deterministic projection rebuild verb, explicit keyset pagination for historical Observatory reads, and two new automated test suites.

**Start at** [Section 2](#2-complexity-inventory-verified-wrong-scaling-offenders) for the verified audit, then [Section 3](#3-target-architecture-five-mechanisms-for-o1-and-odelta-critical-paths) and [Section 4](#4-principle-zero-mechanical-regression-guards).

**Needs your ruling:** None - two owner rulings ([`OQ-CT1`](#OQ-CT1), [`OQ-CT5`](#OQ-CT5)) and eight designer's decisions ([`OQ-CT2`](#OQ-CT2), [`OQ-CT3`](#OQ-CT3), [`OQ-CT4`](#OQ-CT4), [`D-CT1`](#D-CT1), [`D-CT2`](#D-CT2), [`D-CT3`](#D-CT3), [`D-CT4`](#D-CT4), [`D-CT5`](#D-CT5); owner may overturn) are recorded in the [Decision Ledger](#decision-ledger).

**Reads with:** [Companion implementation plan](./constant-time-critical-paths-plan.md) (surveyed implementation slices; the first task profiles the incident before choosing a seam), [Tiered storage and semantic event compaction](./tiered-storage-and-event-compaction.md) (accepted companion design owning `.tillr/telemetry.db`, `history.db`, and `.tillr/archive/`), [Own-process write bytes and in-memory SQLite temporary storage](./loop-pass-write-volume.md) (prior SQLite temp-file fix), [Read-face timing sampler](../reference/tillr-read-face-timing.md) (live latency monitoring), [Landing principles](./landing-principles.md) (the settled rule that cost must not rise with trunk activity), and [the tillr roadmap](../roadmap.md).

---

## 1. Terms, invariants, and scope

Four existing terms keep their meanings from [the tillr roadmap](../roadmap.md), [the read-face timing design](../reference/tillr-read-face-timing.md#1-terms-rulings-and-non-goals), and [the Observatory reference](../reference/observatory-redesign.md): **drain** (the scheduling loop in [`tools/tillr-drain/`](../../tools/tillr-drain/)), **gate** (the check runner in [`tools/tillr-gate/`](../../tools/tillr-gate/)), **read face** (a read-only CLI command such as `tillr drain why` or `tillr watch status`), and **Observatory** (the read-only `tillr-view` CLI and web UI). Five terms are defined here:

- **Critical path** *(coined here)*: any operation executed on every drain pass, every run start or finish, every landing attempt, every `tillr-watch` evaluation tick, every `tillr-view` live dashboard poll, or every interactive read face (`tillr drain why`, `tillr drain plan`, `tillr watch status`). One-off forensic exports and manual migrations are not critical paths.
- **Wrong-scaling dimension** *(coined here)*: a growth variable (such as total historical events $E$, total historical items $I$, total historical runs $R$, total historical landings $L$, total historical lane directories $D$, or total commits on trunk $C$) that grows monotonically over the life of a repository and must not govern critical-path cost.
- **Bounded active set** *(coined here)*: the small set of live entities relevant right now (non-terminal items $I_{\text{active}}$, running leases $K_{\text{live}}$, active holds, active lanes $D_{\text{active}}$, or events committed since the caller's last cursor $\Delta E$).
- **Materialized projection** *(standard database term; see [SQLite triggers](https://sqlite.org/lang_createtrigger.html))*: a queryable SQLite table updated incrementally on writes so readers fetch current state in $O(1)$ or $O(I_{\text{active}})$ without re-folding historical rows.
- **Principle Zero regression guard** *(coined here)*: an automated test that fails CI mechanically before merge whenever a critical-path query reverts to a full table scan or loses scale invariance as historical rows grow by three orders of magnitude.

### Governing invariant

Every critical path in `tillr` must run in $O(1)$, $O(\Delta)$, or $O(\text{active})$ time and I/O with respect to historical store size, directory count, and Git commit depth. No critical path may perform a full table scan on `events`, `items`, `runs`, `read_only_runs`, `landings`, `dispatches`, or `alert_episodes`, nor an unbounded walk over historical `.tillr/lanes/` entries or `main` commit history.

### Non-goals

- Optimizing one-off offline exports (`tillr item export`), one-time schema migrations, or ad-hoc forensic CLI queries (`tillr-trace` full-corpus scans).
- Changing SQLite's storage engine or replacing `.tillr/state.db`.
- Duplicating Tier-2 telemetry or Tier-3 archival storage owned by [Tiered storage and semantic event compaction](./tiered-storage-and-event-compaction.md).
- Implementing code in this design document (implementation slices live in the [companion plan seed](./constant-time-critical-paths-plan.md)).

---

## 2. Complexity Inventory: verified wrong-scaling offenders

The initial audit was verified at commit `c69af0f8` and refreshed against commit `bc43aaf041a8`. Several targeted fixes have already landed on trunk (`c518fd761`, `1fdb75550`, `af13db1d6`, `7ce7f6e51`, `cc0042d09`, and `a47ef7958`); the tables below preserve that audit as the historical baseline. The accepted [companion plan](./constant-time-critical-paths-plan.md) owns the later `91e69daa9f8993ab85c4a6c8056c3f832db6d0e8` ground truth, re-checked at `ce3e85189473323ec1e0b05d5e91c3fd1a70ec57`, and separates landed mechanisms from work that remains.

### 2026-12-22 operational evidence: profile before attribution

Alert `alrt-53b8d4bf096e31739cf35611ca0fe312` (`drain-pass-step-slow`) observed three passes over `120000 ms` in one hour, with the latest pass at `121200 ms`, `87174 ms` attributed to `plan`, and wake cursor `through_seq 398563`. The live drain PID `4738` reported approximately `181%` cumulative CPU. This is evidence that planner history scaling remains worth investigating and that CPU-heavy work is probable; it is **not** proof that the pending-work fold, cache copying, state-partition snapshot, store waiting, Git subprocesses, or child waiting is the responsible seam.

`drain.loop-pass` and `drain.process-cpu` have moved to `.tillr/telemetry.db`, while the supported `tillr-view` event faces and `tillr store events` expose `state.db` events and `tillr-watch status` exposes the finding rather than raw samples. Therefore this incident cannot yet be allocated between CPU time, store work, Git, and child waiting with the supported read faces. The first implementation task is a profiling step that measures each candidate seam before optimization; the `plan` figure and process CPU alone must not be converted into a root-cause claim.

This incident stays under this planner/history-scaling design. `item-request-4e665e97cd` separately owns idle-CPU and heartbeat-cache implementation; this plan must not duplicate or broaden that request into planner, projection, snapshot, or landing work.

### 2.1 Event-log full-history and full-kind folds

At `bc43aaf041a8`, `events` carries six secondary indexes in [`tools/tillr/event/append.go`](../../tools/tillr/event/append.go) (`events_by_object(object_id, seq)`, `events_by_kind(kind, seq)`, `idx_events_object_kind_seq(object_id, kind, seq DESC)`, `idx_events_kind_seq(kind, seq DESC)`, `idx_events_kind_ts(kind, ts DESC)`, and `idx_events_payload_run_id`) plus narrow partial expression indexes in [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go). There is still no `(object_type, seq)` index, and cold opens or Observatory pages still fold full event histories where no materialized projection exists.

| Critical path | Verified code seam | State at `bc43aaf041a8` | Must scale with | Concrete mechanism |
| :--- | :--- | :--- | :--- | :--- |
| Pending-work history fold (cold reads and warm loop iteration) | `ReadPendingHistory` / `FoldPendingHistoryWithMeta` in [`pass.go`](../../tools/tillr-drain/internal/planner/pass.go); `PendingHistoryCacheEntry` in [`pending_cache.go`](../../tools/tillr-drain/internal/planner/pending_cache.go) | Still $O(E_{\text{pending}})$ on cold open (`tillr drain why`, `tillr drain plan`, fresh loop); $O(I)$ in warm loop because `Works` keeps `Done == true` items | $O(I_{\text{active}})$ on cold open; $O(\Delta E)$ on warm tick | Materialized `active_item_work` projection table (evicting terminal items) plus active-only in-memory cache |
| Watch time-window queries | `TillrStoreSource.ReadWindow` in [`tillr_source.go`](../../tools/tillr/watch/tillr_source.go), [`telemetry_source.go`](../../tools/tillr/watch/telemetry_source.go), and [`eval.go`](../../tools/tillr/watch/eval.go) | Partially fixed (`idx_events_kind_ts` in `c518fd761`, bounded window in `af13db1d6`, `telemetry_samples` merge in `cc0042d09`); remaining non-migrated telemetry kinds still live in `events` | $O(\Delta E_{\text{window}})$ | Finish routing remaining telemetry kinds to Tier-2 `telemetry.db` ([`OQ-CT2`](#OQ-CT2)) and keep `ReadWindow` cursor/window-bounded |
| Control Room efficiency window metrics | `WHERE kind IN ('drain.fast-gate-timing', 'drain.lane-cpu', ...) AND ts >= ? AND ts <= ?` in [`control_room_metrics.go`](../../tools/tillr-view/control_room_metrics.go) | Uses `idx_events_kind_ts`, still reads all raw samples in window on every poll | $O(1)$ | Incremental materialized rollup table (`control_room_rollups` / `telemetry_rollups`) for 24h and 7d efficiency buckets |
| Control Room heavy-proof status and median | `SELECT ... FROM events WHERE kind = 'drain.heavy-progress' ORDER BY seq ASC` in [`control_room.go`](../../tools/tillr-view/control_room.go) | Still $O(E_{\text{heavy-progress}})$ on every poll | $O(1)$ | Materialized `heavy_proof_summary` row (current in-flight state plus rolling window of last `50` completed durations) |
| Readiness refusal, retry-ack, and gate-verdict folds | `readRefusals`, `readRetryAcks`, `readRetryAuthorizations`, and verdict scan in [`readiness.go`](../../tools/tillr-drain/readiness/readiness.go) | Partially fixed (`1fdb75550` scoped hot reads to active items); unscoped cold paths still fold historical kinds | $O(I_{\text{active}})$ | Project latest refusal, retry authorization, and verdict onto `active_item_work` |
| Item fault and dirty-boundary fold | `Read` and `ReadForItems` in [`tools/tillr-drain/faults/read.go`](../../tools/tillr-drain/faults/read.go) and [`cache.go`](../../tools/tillr-drain/faults/cache.go) | Partially fixed (warm cache in `a47ef7958`, scoped `ReadForItems` in `1fdb75550`); cold open still folds from `seq = 0` | $O(I_{\text{active}})$ | Materialized `active_item_faults` table (inserted on hold, deleted on clear or terminal transition) |
| Observatory run, landing, conflict, call, and usage scans | `running_work.go`, `running.go`, `waiting_conflict.go`, `landings.go`, `landing_calls.go` (`object_type = 'call'`, unindexed), `usage.go` (`run.finish` with `json_extract`) in [`tools/tillr-view/`](../../tools/tillr-view/) | Still $O(E_{\text{kind}})$ or $O(E)$ full table scan on every page load | $O(I_{\text{active}})$ or $O(\text{page\_size})$ | Materialized active projections, explicit `spend_status` column on `runs`, and keyset-paginated archive queries ([`OQ-CT4`](#OQ-CT4)) |
| Item worker-record lookup | `readWorkerRecordsOfItem` (`run.progress`, `run.children-recorded`, `run.observation-error` filtered by unindexed `json_extract(payload, '$.item_id')`) in [`worker_records.go`](../../tools/tillr-view/worker_records.go) | Still $O(E_{\text{progress}})$ per Item page load | $O(E_{\text{item\_runs}})$ | Query strictly through `events_by_object` for the item's known `run_id` set (no payload scan across all runs) |
| Event-cache slice copying and `ObjectTypes` scan | `eventCache.readSelected` in [`eventcache.go`](../../tools/tillr/store/eventcache.go) and `readNarrow` in [`narrowcache.go`](../../tools/tillr/store/narrowcache.go) | Still $O(E_{\text{kind}})$ copy and sort per call; $O(E)$ scan for `ObjectTypes` | $O(\Delta E)$ | Replace whole-history `EventsOfKind` callers with cursor-based `seq > last_seq` incremental consumers and remove `ObjectTypes`-only scans |

### 2.2 Full-table scans of unbounded historical tables

| Critical path | Verified code seam | State at `bc43aaf041a8` | Must scale with | Concrete mechanism |
| :--- | :--- | :--- | :--- | :--- |
| State-partition reconciliation snapshot | `ReadSnapshot` in [`tools/tillr/statepartition/snapshot.go`](../../tools/tillr/statepartition/snapshot.go) | Conflict reads scoped (`c518fd761`), but still scans all rows of `items`, `runs` (filtering `isLiveRunState` in Go), `read_only_runs`, `landings`, `item_edges`, and `item_splits` | $O(I_{\text{active}} + K_{\text{live}})$ | Partial indexes on live states (`runs` live, `items` non-terminal, `holds` active, `read_only_runs` unsettled), active-conflict projection, and targeted `landings` lookup for non-terminal items only |
| Landing proof and duplicate-commit check | `SELECT ... FROM landings WHERE trunk_after = ? AND result = ?` in [`proof.go`](../../tools/tillr-land/land/proof.go) and [`landing.go`](../../tools/tillr-land/land/landing.go) | Still $O(L)$ full table scan: `landings_trunk` is `(trunk_before, trunk_after)`, so `trunk_after` is not the leading column | $O(\log L) \approx O(1)$ | Add index `landings_trunk_after(trunk_after, result)` in [`tools/tillr-land/schema/ddl/ddl.go`](../../tools/tillr-land/schema/ddl/ddl.go) |
| Watch sidecar projections (`items`, `fixer_checks`, `workflow_selections`) | `TillrStoreSource.Project` calling `loadAllItems`, `loadAllFixerChecks`, `loadAllWorkflows` in [`tillr_source.go`](../../tools/tillr/watch/tillr_source.go) and [`watch_reader.go`](../../tools/tillr-item/schema/watch_reader.go) | Still $O(I)$ full `items` table load on every watch pass | $O(I_{\text{active}})$ | Filter projections to non-terminal items (using `items_active` partial index) plus point lookups for any recently referenced terminal subject |
| Watch status and silence counts | `GROUP BY state` / `settlement_state` / `triage_state` in [`status.go`](../../tools/tillr/watch/status.go) and correlated `WHERE a.silence_id = s.silence_id` in [`silences.go`](../../tools/tillr/watch/silences.go) | Still $O(A_{\text{total}})$ full scan of all historical resolved `alert_episodes` | $O(A_{\text{open}})$ or $O(1)$ | Partial indexes on open/unsettled episodes plus `alert_episodes_silence(silence_id)` and materialized episode counters |
| Observatory and item-order full `items` loads | `serveread.go`, `lanes.go`, `split.go`, `disabled_tests.go` in [`tools/tillr-view/`](../../tools/tillr-view/); `order_places.go`, `reconcile.go`, `followups.go`, `sync.go` in [`tools/tillr-item/item/`](../../tools/tillr-item/item/) | Still $O(I)$ full `items` table scans on every poll or queue reorder | $O(I_{\text{active}})$ or $O(\text{page\_size})$ | Scope live queries to non-terminal states via partial/covering index `(state, rank, item_id)` and keyset-paginate closed/landed archives ([`OQ-CT4`](#OQ-CT4)) |
| High-churn telemetry bloat in `events` | `drain.process-cpu`, `drain.tmp-usage`, `drain.loop-pass`, `drain.system-cpu` (moved to `telemetry.db` in `cc0042d09`); remaining `drain.read-face-timing`, `drain.lane-cpu`, `drain.heavy-progress`, `drain.heartbeat`, `drain.fast-gate-timing`, legacy `run.child-session` | Partially fixed (`tools/tillr-drain/internal/telemetrydb/telemetrydb.go` landed); remaining high-churn kinds still append to `state.db` `events` | $O(1)$ bounded Tier-2 storage | Complete migration of remaining telemetry kinds into `.tillr/telemetry.db` per [`OQ-CT2`](#OQ-CT2) and [tiered storage](./tiered-storage-and-event-compaction.md) |

### 2.3 Filesystem and `/proc` walks scaled to historical directories

Live stores accumulate over 2,200 historical item directories under `.tillr/lanes/`. Every full `os.ReadDir(laneRoot)` scales linearly with total historical items ever staged.

| Critical path | Verified code seam | State at `bc43aaf041a8` | Must scale with | Concrete mechanism |
| :--- | :--- | :--- | :--- | :--- |
| Idle worktree collection and live-child check | `collectIdleWorktrees` in [`worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go) calling `liveChildProcessChecker` -> `LiveRunWorkerPIDs` in [`workers.go`](../../tools/tillr-drain/internal/procguard/workers.go) | `/proc` scan hoisted to once per sweep in `a47ef7958` ($O(D + P)$), but still calls `os.ReadDir(l.cfg.LaneRoot)` over all $D$ directories | $O(D_{\text{active}} + P)$ | Keep single-pass `/proc` snapshot and iterate only SQLite-indexed `lane_dirs` entries ([`OQ-CT3`](#OQ-CT3)) |
| Lane disk-budget measurement | `MeasureLaneRoot` in [`budget.go`](../../tools/tillr-drain/internal/worktreebudget/budget.go) and [`cache.go`](../../tools/tillr-drain/internal/worktreebudget/cache.go) | Cached in memory (`a47ef7958`) and skips `node_modules`/`.venv`/`target` (`5a4c27d59`), but cache misses still call `os.ReadDir(laneRoot)` over all $D$ entries | $O(D_{\text{active}})$ | Measure only active/indexed `lane_dirs` entries and update cached per-lane byte estimates on run settlement |
| Pre/post-run boundary snapshots | `TakePlainBoundary` (`os.ReadDir(absLaneRoot)` + `statPlainEntry` on all entries) in [`plain.go`](../../tools/tillr-drain/internal/boundary/plain.go) | Still $O(D)$ before and after every worker run | $O(D_{\text{active}})$ | Snapshot only the active lane set from `lane_dirs` (and remove ended directories promptly per [`OQ-CT3`](#OQ-CT3)) |
| Ended-item lane reclamation and operator brief | `reclaimEndedItemLanes` in [`ended_item_lane.go`](../../tools/tillr-drain/drain/ended_item_lane.go); `operator_brief.go` in [`tools/tillr-cli/operator_brief.go`](../../tools/tillr-cli/operator_brief.go) | Still $O(D)$ `os.ReadDir(laneRoot)` (plus `filepath.WalkDir` per worktree in `operator_brief.go`) | $O(D_{\text{pending\_reclaim}})$ | Query indexed `lane_dirs` for ended lanes awaiting collection and remove them immediately after settlement and green-ref containment ([`OQ-CT3`](#OQ-CT3)) |

### 2.4 Unbounded Git history walks

| Critical path | Verified code seam | State at `bc43aaf041a8` | Must scale with | Concrete mechanism |
| :--- | :--- | :--- | :--- | :--- |
| Advancing global green watermark | `DeriveGlobalGreen` (`git rev-list --first-parent <trunkRef>`) in [`watermarks.go`](../../tools/tillr-drain/heavyrun/watermarks.go) | Still $O(C)$ (walks every commit on `main` since repository genesis) | $O(\Delta C)$ (commits since previous `refs/tillr/green`) | Walk `oldGreen..trunkRef` (bounded to commits after the current green ref); fall back to pairwise `git merge-base --is-ancestor` across the required check commits only when `oldGreen` is unset or non-ancestor |
| Rebased landing detection | `RebasedLanding` (`git rev-list --first-parent <tip>` + full `landings` scan + per-row `git cat-file -e`) in [`heavy_rebase.go`](../../tools/tillr-drain/heavyrun/heavy_rebase.go) | Still $O(C + L)$ | $O(\Delta C_{\text{rewrite}})$ | Bound the commit walk to `greenCommit..tip` (or `trunk_history.lost_tip` merge base) and query only `landings` whose `event_seq` is within the unproved window |
| Operator brief unproved commit count | `git rev-list --count <tip>` fallback in [`operator_brief.go`](../../tools/tillr-cli/operator_brief.go) | Still $O(C)$ when green ref is absent | $O(1)$ / bounded | Cap with `--max-count=1000` and display `1000+` rather than walking genesis |

---

## 3. Target architecture: five mechanisms for $O(1)$ and $O(\Delta)$ critical paths

### 3.1 Mechanism 1: Incremental materialized projections with one-writer discipline

Every state currently reconstructed by folding `events` from `seq = 0` or scanning terminal rows moves to a small materialized projection table whose row count is bounded by the active set:

- **`active_item_work` and `active_item_pending_events` ([`D-CT1`](#D-CT1), landed in `b56b8f21b53d`)**: owned by [`tools/tillr-drain/internal/pendingprojection/projection.go`](../../tools/tillr-drain/internal/pendingprojection/projection.go) and registered via [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go). `active_item_work(item_id, head_seq, updated_at)` tracks non-terminal items, and `active_item_pending_events` stores their normalized pending-work event rows (preserving `revision` without lossy JSON truncation) with `ON DELETE CASCADE` so terminal transitions (`landed`, `closed`, `resolved-elsewhere`, `completed`) evict both the item row and its projected pending events. [`tools/tillr-drain/internal/planner/pass.go`](../../tools/tillr-drain/internal/planner/pass.go) reads this projection via `pendingprojection.ReadEvents`. Remaining `ct1` work must preserve this normalized schema and ownership rather than replacing `active_item_work` with a denormalized JSON-array column.
- **`active_item_faults` ([`D-CT1`](#D-CT1))**: owned by the public leaf package `tools/tillr-drain/projections` (registered via [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go), importing only the standard library, `event`, `store`, and `tools/tillr-drain/internal/pendingprojection` so `schema` never links the drain loop). Stores active item holds keyed by `(item_id, reason)` from `drain.item-fault`, `drain.item-fault-cleared`, and non-clean `boundary.check` (`host-boundary-violation`), evicting all rows on clear or terminal transition (`landed`, `closed`, `resolved-elsewhere`, `completed`) and never repopulating faults for already-terminal items.
- **`heavy_proof_summary` and `control_room_rollups` ([`D-CT1`](#D-CT1))**: `heavy_proof_summary` is a `state.db` single-row summary owned by `tools/tillr-drain/projections`, containing the current in-flight proof state, latest heavy-fault and clear state, and a bounded ring of at most the last `50` completed heavy-proof durations; [`tools/tillr-view/control_room.go`](../../tools/tillr-view/control_room.go) (`projectControlRoomTrunkSQL`) reads it in $O(1)$ on migrated stores without replaying unbounded `drain.heavy-progress` history (falling back strictly read-only only when the table is absent or stale on an unmigrated store per [Section 5](#existing-stores-on-ship-day)). `control_room_rollups` *(landed in `a876ff84993d`)* is a fixed-bucket projection in `telemetry.db`, co-located with its authoritative `telemetry_samples` (`24` hourly and `7` daily efficiency buckets). Keeping telemetry rollups out of `state.db` avoids a duplicate telemetry ring and gives the sample and rollup writes one SQLite transaction boundary.
- **One-writer rule, hook substrate, and database ownership ([`OQ-CT1`](#OQ-CT1), [`D-CT1`](#D-CT1))**: Each projection is updated synchronously in the same SQLite database transaction as its source write, using Go-side projection helpers rather than SQLite JSON triggers (settled by [`OQ-CT1`](#OQ-CT1)). For `state.db`, projection packages register DDL (`store.RegisterDDL`), per-table first-writable-migration backfills (`store.RegisterTableBackfill`), and in-transaction write hooks (`store.RegisterAppendHook` in [`tools/tillr/store/registry.go`](../../tools/tillr/store/registry.go), invoked by `store.Tx.Append` in [`tools/tillr/store/write.go`](../../tools/tillr/store/write.go)) without adding a parallel projector registry or SQL-prefix interception on `store.Tx.Exec`. `tools/tillr-drain/projections` registers independent backfills against `"active_item_faults"` and `"heavy_proof_summary"` (never colliding on `"active_item_work"`, which `pendingprojection` already owns), so both fresh stores and existing schema-v10 stores backfill the new tables on first writable open. `control_room_rollups` lives with `telemetry_samples` in `telemetry.db`, and a telemetry append plus affected rollup commit or roll back together. No read face ever mutates a projection.
- **Rebuild path and watermarks ([`D-CT1`](#D-CT1))**: If a schema upgrade or recovery leaves a projection out of sync, `projections.Rebuild` (in the public `tools/tillr-drain/projections` package, callable by `tillr-store rebuild-projections` across Go's `internal` package boundary) deterministically rebuilds all three `state.db` projections in one exclusive `state.db` write transaction — delegating `active_item_work` and `active_item_pending_events` to `pendingprojection.Rebuild`, replacing `active_item_faults` and `heavy_proof_summary`, and recording only `projection_head_seq` and the `pending_projection_rebuild_v2` marker in `meta` (no undesigned extra `meta` keys). The marker says the pending-work projection was rebuilt whole by a version that also catches up events written by programs without the append hook. In a store without it, reads take each active item's history from the event log, and the first hooked append runs `pendingprojection.Rebuild` once. `tillr-store rebuild-projections` then separately rebuilds `control_room_rollups` in one exclusive `telemetry.db` transaction recording `control_room_rollup_sample_id`. The verb does not claim one atomic cross-database commit. A state watermark never asserts telemetry coverage; after a crash between rebuild commits, rerunning the verb deterministically repairs whichever database is stale.
- **Degenerate inputs and failure handling**: On an empty store or zero active items, every projection returns an empty set in $O(1)$ without error. If a write transaction rolls back, the projection update rolls back atomically with the event append.

### 3.2 Mechanism 2: Cursor-based $O(\Delta)$ readers and active-set eviction

Long-lived consumers (`tillr-drain loop`, `tillr-watch`, `tillr-view`) must never re-read or re-copy history from `seq = 0`:

- Every incremental consumer persists or tracks `last_seq` and queries `WHERE kind = ? AND seq > ? ORDER BY seq`.
- Warm in-memory caches (`PendingHistoryCacheEntry`) evict items as soon as they reach a terminal state so in-memory maps stay $O(I_{\text{active}})$ rather than $O(I)$.
- Store replacement detection (checking that the event at `last_seq` still matches its cached kind and timestamp) stays intact so a restored database cleanly resets the cursor to `0` and triggers one bounded rebuild.

### 3.3 Mechanism 3: Covering and partial indexes plus bounded telemetry storage

SQLite supports partial indexes (`WHERE ...`) and composite covering indexes that keep active-set lookups tiny even when historical tables hold 100,000+ rows:

- **`landings`**: add `landings_trunk_after(trunk_after, result)` so every `proof.go` and `landing.go` lookup is an index seek.
- **`runs`**: add partial index `runs_live(state, run_id, item_id, lane_id) WHERE state NOT IN ('finished', 'failed', 'interrupted', 'reaped', 'cancelled')` so `statepartition.ReadSnapshot` reads only live runs; add an explicit `spend_status` column on `runs` so usage views never scan `run.finish` JSON payloads.
- **`items`**: add partial index `items_active(state, rank, item_id) WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere')` so planners, `statepartition`, `tillr-watch`, and `tillr-view` never touch landed or closed items.
- **`alert_episodes`**: add partial index `alert_episodes_active(state, rule_id, subject_key) WHERE state != 'resolved'`, `alert_episodes_unsettled(settlement_state, state) WHERE settlement_state != 'settled'`, and `alert_episodes_silence(silence_id) WHERE silence_id IS NOT NULL`.
- **`events`**: rely on `idx_events_kind_ts(kind, ts DESC)` and `idx_events_object_kind_seq(object_id, kind, seq DESC)` (landed in `c518fd761`) for domain-event time-window and object-kind queries; never add `DELETE`-based pruning on `events` for telemetry.
- **High-churn telemetry isolation ([`OQ-CT2`](#OQ-CT2))**: Route the bounded set of high-frequency, droppable samples to the dedicated Tier-2 `.tillr/telemetry.db` (`telemetry_samples` + `telemetry_rollups`), exactly as settled by [D-TS6](./tiered-storage-and-event-compaction.md#D-TS6). This includes timing, CPU, loop-pass, and housekeeping samplers, but not the durable `drain.heavy-progress` domain transition family: that remains in `state.db` so `heavy_proof_summary` and its event source commit together. Production loop liveness uses `drain_sessions`; only legacy `drain.heartbeat` samples move to telemetry. Do not introduce duplicate ring-buffer tables inside `state.db`; keep `state.db` `events` strictly append-only for domain history.

### 3.4 Mechanism 4: Active-set directory indexing and single-pass `/proc` snapshots

- **Active lane directory index ([`OQ-CT3`](#OQ-CT3))**: Track every on-disk lane directory in an indexed SQLite table `lane_dirs(lane_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, path TEXT NOT NULL, state TEXT NOT NULL, preserved INTEGER NOT NULL DEFAULT 0, cached_bytes INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL)` maintained synchronously by lane staging and reclamation. `collectIdleWorktrees`, `reclaimEndedItemLanes`, `MeasureLaneRoot`, `TakePlainBoundary`, and `operator_brief.go` query `lane_dirs` instead of calling `os.ReadDir(laneRoot)` over unbounded historical directories.
- **Immediate post-settlement directory hygiene ([`OQ-CT3`](#OQ-CT3))**: Remove ended item directories promptly after terminal settlement (`landed`, `closed`, `resolved-elsewhere`) and green-ref containment (for `landed` items) once no live run worker process holds the directory, unless `preserved = 1` (active fault/hold or explicit operator preservation). Historical forensic artifacts live in Git commits and Tier-3 `history.db` + `.tillr/archive/`, not in stale `.tillr/lanes/` directories.
- **Drift and failure handling**: If a directory recorded in `lane_dirs` is already absent on disk (`ENOENT`), reclamation treats it as already removed and deletes the `lane_dirs` row. A one-time migration backfill (and on-demand `tillr-store rebuild-projections`) reconciles any pre-existing on-disk directories under `.tillr/lanes/` into `lane_dirs` so legacy ended directories drain cleanly.
- **Single-pass `/proc` snapshot**: Keep the single-pass `liveChildProcessChecker` snapshot (landed in `a47ef7958`) taken once outside `ReadTx` at the start of each collection or reap sweep and passed into per-directory checks, bounding collection to $O(D_{\text{active}} + P)$.

### 3.5 Mechanism 5: Bounded Git history walks

- **`DeriveGlobalGreen`**: Read the current `refs/tillr/green` SHA (`oldGreen`) first. When `oldGreen` is set and is an ancestor of `trunkRef`, run `git rev-list --first-parent oldGreen..trunkRef` so the walk covers only commits since the last green advance ($O(\Delta C)$). Only when `oldGreen` is absent or rewritten fall back to pairwise `git merge-base --is-ancestor` over the required check green commits ($O(K_{\text{checks}})$).
- **`RebasedLanding`**: Bound the first-parent set to `greenCommit..tip` (or `merge-base(lostTip, tip)..tip`), and query `landings` only for rows whose `event_seq` is at or after the oldest unproved landing.
- **`operator_brief.go`**: Pass `--max-count=1000` to `git rev-list --count` whenever no lower bound SHA exists, displaying `1000+` when capped.

### 3.6 Observatory active-set defaults and keyset archive pagination

Per [`OQ-CT4`](#OQ-CT4) and [Tiered storage and semantic event compaction](./tiered-storage-and-event-compaction.md#governing-invariants):

- **Live views (`Control Room`, `Queue`, `Running`, `Waiting`)**: Scope every live `tillr-view` endpoint strictly to active (non-terminal) items, live runs, materialized projections (`active_item_work`, `active_item_faults`, `heavy_proof_summary`, `control_room_rollups`), and bounded `24h`/`7d` `telemetry.db` rollups. Live polls never scan terminal items, full `events`, or `history.db`.
- **Keyset-paginated historical archives**: Historical item, run, and landing endpoints require explicit keyset cursor pagination (`before_seq` and `limit`, defaulting to `limit = 50`, clamped to `1 <= limit <= 200`, returning `next_cursor` or empty when exhausted). On an empty archive or cursor past the oldest row, return an empty page with `next_cursor = ""` in $O(1)$.
- **Item worker-record lookup**: `readWorkerRecordsOfItem` queries strictly via `events_by_object` for the item's known `run_id` set, never scanning `events` payloads with `json_extract(payload, '$.item_id')`.

### 3.7 End-of-pass readiness refresh

*Designer's decision [`D-CT4`](#D-CT4), 2026-12-25, answering an operator request; the owner may overturn it. Not built when this was written.*

The **readiness snapshot** *(coined here)* is the single row in the `queue_disposition` table that records, for each planned item, whether it can run or why it is held. A pass publishes one when it plans. Its own later writes (a dispatch, a settlement) make that snapshot out of date, so `refreshQueueDisposition` in [`queue_disposition.go`](../../tools/tillr-drain/drain/queue_disposition.go) plans once more at the end of the pass and before the loop waits. [`D-CT5`](#D-CT5) below limits that second plan to an idle loop. A filed request reports that this refresh took more than `120` seconds on a `1.7 GB` store.

No profile of that store is in this repository, so the cost that dominated there is unknown. Reading the refresh's code does show reads that break the [governing invariant](#governing-invariant), and the pass's own planning step makes the same reads.

**Mechanism.** Keep one planner and one full set of decisions per refresh, and bound each of these reads:

| Read on the refresh path | What it reads now | Bound |
| :--- | :--- | :--- |
| Holds kept in the loop's memory: `readLocalHoldSnapshot` in [`loop.go`](../../tools/tillr-drain/drain/loop.go) | When any such hold exists, every `items` row; for staging-failure holds, also the newest retry of every item and the newest restore event of every lane. When a hold carries a content version, `ReadAllItemContentVersions` in [`start_version.go`](../../tools/tillr-drain/internal/docintake/start_version.go) also hashes every item and criterion again after any item event | Only the held items, and only the lanes that their hold reasons name |
| Landed items that still owe a live check: `ReadOwedProofsTx` in [`owed.go`](../../tools/tillr-drain/internal/liverun/owed.go) | Every live-run event, and every live-run criterion on every landed item, with further lookups for each | For the planner, only landed items that a planned item's edge names or that `FailedItemSet` is asking about. Other callers keep the full read |
| Circuit-breaker diagnoses: `readBreakerTriages` in [`breaker_triage.go`](../../tools/tillr-drain/internal/planner/breaker_triage.go) | Every diagnosis event ever recorded | Only the items being planned, by item and event kind |
| Replacement edges: `readReplacesMap` in [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go) | Every `replaces` edge ever recorded | Only replacements reachable from the blockers of planned items, following a chain of replacements to its end |

If the guard below exposes another read on this path that grows with history, bound it the same way in the same change. The same store must give the same decisions before and after.

Pending work needs no new cache. The refresh already shares `PendingHistoryCacheEntry` with the pass that ran before it, and that cache reads only events after its last cursor.

**Lock wait.** The refresh also takes `planCollectionMu`, the lock that keeps idle-worktree collection from deleting a checkout while a plan is being made. Collection holds it while it saves and deletes a checkout. The refresh's timer starts before the lock is acquired, so a long wait looks like slow planning. Time the wait as its own pass phase, `refresh_queue_disposition_wait`, and start `refresh_queue_disposition` once the lock is held. Keep the lock. If the wait proves to be the slow part on a live store, that is a separate change.

**Guard.** The heavy check [`constant-time-drain-scale`](../../tools/gate/checks/constant-time-drain-scale.json) did not catch these reads. Its planner fixture grows only landed items and their runs, and it calls the planner directly, without the hold read above. Add a case to `TestPrincipleZeroDrainHotPathScaleInvariance` in [`trunk_release_test.go`](../../tools/tillr-drain/drain/trunk_release_test.go), which that check already runs:

- Build two stores with the same active items and `100` versus `3,000` landed items. Give each landed item a retry, a proved live-run criterion with its landing and passing live-run event, a diagnosis event, and a `replaces` edge. Give one active item an in-memory hold with a content version.
- Before each sample, append an item event so that the refresh cannot return early on a current snapshot. Then call `refreshQueueDisposition` itself.
- Fail when the number of SQL rows returned differs between the stores, or when the [wall-time bound](#wall-time-sampling) is exceeded. Check that both stores publish the same item entries.

This fixture is the acceptance measurement. The operator confirms the `120` second figure on the reported store after pickup, from the two pass phases above and from the `plan` phase, which makes the same reads. A build worker has no such store and does not claim that figure.

#### When the refresh may plan

*Designer's decision [`D-CT5`](#D-CT5), 2026-12-25, answering a second operator request; the owner may overturn it. It narrows when the refresh runs. [`D-CT4`](#D-CT4) still governs what the refresh reads when it does run. Not built when this was written.*

The second request reports passes of `76` to `213` seconds, of which this refresh took `13` to `41` seconds on top of a `20` to `59` second planning step. Those figures come from the operator's live telemetry and are not reproduced in this repository. The code does show the repeated work: the planning step already publishes a readiness snapshot from its own result, and a pass that then writes anything relevant plans everything again only to replace that snapshot.

The replacement buys little while work is moving. The loop's next pass plans and publishes again. Until then, the only reader outside the loop, `readStatuslineQueueHolds` in [`statusline_queue.go`](../../tools/tillr-view/statusline_queue.go), does not mistake the older snapshot for a current one. It compares the snapshot's event position with the store and shows the older counts with their age, as in `2 queued (last planned 1m ago: 2 ready, 0 held)`. A snapshot more than five minutes old is not shown at all.

**Rule.** The loop plans only for the snapshot in one place: just before it waits while it holds an **idle record** *(coined here)*. That is the state `captureIdleState` in [`idle.go`](../../tools/tillr-drain/drain/idle.go) saves when a full pass found nothing to dispatch and nothing running. In every other case the snapshot that the planning step published stands until the next planning step.

- Remove the refresh at the end of `passMode` in [`pass.go`](../../tools/tillr-drain/drain/pass.go), and the one after a completion inside `waitForTrigger` in [`trigger.go`](../../tools/tillr-drain/drain/trigger.go).
- Keep the refresh at the start of `waitForTrigger`, but call it only when an idle record is held. Put that condition at the call, not inside `refreshQueueDisposition`, so the guard above can still call the function directly.
- Leave `refreshQueueDisposition` itself, its lock and its early return on a current snapshot as [`D-CT4`](#D-CT4) describes them.

The idle case keeps its refresh because no later pass would do the job. An idle loop skips the planning step on each wake until something changes, so without the refresh its snapshot would pass five minutes and the status line would lose its counts. Nothing is waiting to be dispatched at that point.

Some passes run the planning step more than once in order to dispatch: after replacing a retried candidate, after a canceled claim, or when the trunk moves during planning. Those runs decide work, so they stay, and each published result comes from the run that made it.

**Tests.** In `tools/tillr-drain/drain/`:

- A pass that dispatches and needs no such repeat makes one planning pass, and the stored snapshot carries that plan's event position. The same holds for a pass that settles a run.
- A loop that goes idle after its own writes still stores a current snapshot before it waits.
- Publishing a result that covers `1,000` items takes under `100 ms`, measured as the fastest of `20` publications so that a burst of machine load cannot fail it.

`TestLoopPassRefreshesQueueDispositionAfterDispatchAndSettlement` and `TestLoopPassRefreshesQueueDispositionWhenItemChangesDuringPlanning` in [`queue_disposition_test.go`](../../tools/tillr-drain/drain/queue_disposition_test.go) assert the old end-of-pass refresh. Change them to this rule in the same commit.

---

## 4. Principle Zero mechanical regression guards

Design discipline alone does not keep critical paths constant-time across dozens of future agent landings. Two mechanical test suites enforce the invariant automatically:

### 4.1 Automated `EXPLAIN QUERY PLAN` no-full-`SCAN` gate

Extend the existing pattern from `TestPerObjectAndPerKindEventReadsUseAnIndex` in [`tools/tillr/store/events_index_test.go`](../../tools/tillr/store/events_index_test.go) into a repository-wide critical-path query registry tested on every change:

- Every critical-path SQL query across `tools/tillr/`, `tools/tillr-drain/`, `tools/tillr-view/`, `tools/tillr-watch/`, `tools/tillr-item/`, and `tools/tillr-land/` is registered in a table-driven test suite against a migrated schema populated with representative statistics (`ANALYZE`).
- The test runs `EXPLAIN QUERY PLAN` on each query and fails if any plan step contains `SCAN <unbounded_table>` (for `events`, `items`, `runs`, `read_only_runs`, `landings`, `dispatches`, `node_runs`, `alert_episodes`) or an avoidable `USE TEMP B-TREE FOR ORDER BY` on an unbounded table.
- Because `EXPLAIN QUERY PLAN` runs in milliseconds on an in-memory SQLite database, it belongs in the fast pre-gate suite.

### 4.2 Synthetic scale-invariance tests (`100` vs `100,000` historical rows)

An indexed query can still scale linearly if it scans all rows of a growing kind or all rows of an unbounded table (for example, `USING INDEX events_by_kind` scanning 100,000 `drain.heavy-progress` rows). Scale-invariance tests catch what `EXPLAIN QUERY PLAN` alone misses:

- Build a deterministic synthetic fixture generator that creates two stores with identical active state (`10` active items, `3` live runs, `3` active lane directories, `5` open alerts) but different historical scale:
  - **Small store**: `100` historical landed items, `100` historical runs, `100` historical landings, `100` historical alerts, `500` historical events, `10` historical `.tillr/lanes/` entries.
  - **Large store**: `100,000` historical events (including `50,000` high-churn telemetry rows and `20,000` `drain.started` / `gate.verdict` / `drain.refusal` rows), `5,000` historical landed items, `5,000` historical runs, `5,000` historical landings, `5,000` resolved alerts, and `2,500` historical `.tillr/lanes/` entries.
- Execute each critical path (`passPlans`, `Why`, `statepartition.ReadSnapshot`, `collectIdleWorktrees`, `TillrStoreSource.ReadWindow` + `Project`, `control_room` payload, `land.Proof`) against both stores and assert:
  1. **Bounded row/entry visits**: SQLite row reads (via a read counter or `eventRowsRead`), `os.ReadDir` entry counts, and `/proc` scan counts on the Large store stay within `2x` of the Small store (and strictly $O(1)$ in historical row count). The store's counter, `SQLRowsRead`, counts the rows a query returns, not the rows SQLite visits to find them.
  2. **Bounded wall-time ratio**: The fastest wall time on the Large store stays within `2x` of the fastest on the Small store, with a floor of `5 ms`. This stays a failing assertion, because a query that visits all of history but returns the same few rows does not move the counter above. How the time is sampled is set out in [Wall-time sampling](#wall-time-sampling).
- Per [`OQ-CT5`](#OQ-CT5), the millisecond `EXPLAIN QUERY PLAN` no-full-`SCAN` suite runs in the fast pre-gate and the `100k`-row synthetic scale-invariance suite runs in the heavy gate.

#### Wall-time sampling

*Designer's decision [`D-CT3`](#D-CT3), 2026-12-25; the owner may overturn it. Not built when this was written: `TestPrincipleZeroScaleInvariance` in [`tools/tillr/store/critical_path_guard_test.go`](../../tools/tillr/store/critical_path_guard_test.go) then compared the median of three back-to-back runs per store.*

A filed request recorded that test failing once and then passing on the same tree, with a small-store median of `83.969us`, a large-store median of `9.275946ms` and `5ms` allowed. A median of three fails when two neighboring runs are slowed, so one short burst of machine load is enough. Load can only add time to a run. The fastest of many runs is therefore the closest reading of what the query itself costs, and a query that really visits all of history is slow in every run, including its fastest.

The test samples wall time this way:

- Run `20` rounds. Each round runs every critical path once on the Small store and once on the Large store, so the samples for one path are spread across the whole measurement instead of sitting next to each other.
- For each path, compare the fastest Large sample with the fastest Small sample. Fail when Large exceeds the greater of `2x` Small and `5 ms`.
- Always run all `20` rounds. Do not stop early on a pass, and do not measure again after a failure.
- Compare outputs in every round, and keep the largest row and entry count seen in any round.
- Make the comparison a function of two lists of samples, so that a unit test with fixed durations covers both directions without a clock: one undisturbed Large sample among slow ones passes, and a Large list that is slow throughout fails.

If all `120` large-store runs (six paths, `20` rounds) and all `120` small-store runs took the recorded `9.3 ms`, sampling would add about `2.2` seconds, against the check's `120` second limit.

Two limits remain. Growth that costs less than `5 ms` at `100,000` rows passes, as it did before; the query-plan suite in [Section 4.1](#41-automated-explain-query-plan-no-full-scan-gate) is the guard for that. A cost that appears only in some runs no longer fails this test.

---

## 5. Rollout, risks, and observable done state

### Incident triage invariant

A slow-pass alert names the next measurement, not a chosen implementation. Before a build slice changes a suspected seam, the planner profile must distinguish own-process CPU from SQLite/store time, Git subprocess time, child waiting, and unrelated `drain` steps. If the incident points to idle-CPU or heartbeat-cache behavior, it is handed to `item-request-4e665e97cd` rather than expanded into this design.

### Existing stores on ship day

On first writable open after upgrade, `store.migrate` applies the `state.db` indexes and projections in one `IMMEDIATE` transaction and runs a one-time backfill for `active_item_work`, `active_item_faults`, `heavy_proof_summary`, and `lane_dirs` (importing any existing `.tillr/lanes/` entries once so ended directories drain cleanly). The telemetry writer/migrator independently applies and backfills telemetry-owned `control_room_rollups` in one `telemetry.db` transaction, committing the resulting `control_room_rollup_sample_id`. These are separate database-local migrations, not a claimed cross-database atomic upgrade. Read-only faces (`tillr drain why`, `tillr-view`, `tillr watch status`) remain strictly read-only and never migrate or mutate projections; if opened against an unmigrated store, they either report the schema-version mismatch clearly or fall back read-only until `tillr-drain` or `tillr-store` migrates the affected store.

### Forbidden behaviors

- Never mutate a projection table or run schema migrations from a read-only face.
- Never use SQLite JSON triggers to maintain projections ([`OQ-CT1`](#OQ-CT1)).
- Never introduce duplicate telemetry ring-buffer tables in `state.db` or `DELETE`-based telemetry pruning on `state.db`'s `events` table ([`OQ-CT2`](#OQ-CT2)).
- Never call `os.ReadDir(laneRoot)` or unbounded `git rev-list <tip>` (without a lower bound or `--max-count`) on a critical path.
- Never serve unbounded full-history item, run, or landing lists from live Observatory endpoints ([`OQ-CT4`](#OQ-CT4)).

### Risks and mitigations

| Risk | Mitigation |
| :--- | :--- |
| Projection drift between source rows and materialized tables | Maintain each projection atomically in the same database transaction as its source (`store.Tx` for state projections; the telemetry transaction for `control_room_rollups`), verify parity and rollback in tests, and ship `tillr-store rebuild-projections` with independent database-local watermarks and crash recovery. |
| Added indexes slow down write transactions | Use narrow partial indexes (`WHERE state NOT IN (...)`) so terminal rows are never indexed, keeping index B-trees tiny and write overhead negligible. |
| `lane_dirs` table drifts from on-disk `.tillr/lanes/` after manual deletion or crash | Treat `ENOENT` on reclamation as already removed, and reconcile any untracked on-disk directories during startup migration or `tillr-store rebuild-projections`. |
| Scale-invariance wall-time assertions flake on noisy CI hosts | Assert deterministic work counters (SQLite rows returned, `/proc` scans, `ReadDir` entries) first. Keep the wall-time ratio as a second failing assertion, only inside the dedicated heavy-gate suite ([`OQ-CT5`](#OQ-CT5)), with a `5 ms` floor and the fastest of `20` interleaved samples per store ([`D-CT3`](#D-CT3)). |

### Observable done state

An operator running a store with `100,000+` historical events, `5,000+` landed items, and `2,500+` historical lane directories observes:

- `tillr drain why`, `tillr drain plan`, `tillr watch status`, and `tillr-view` Control Room respond in tens of milliseconds (confirmed by `drain.read-face-timing` samples).
- `drain.loop-pass` pass duration and own-process write volume stay flat as the store ages.
- `.tillr/lanes/` contains only active, pending-reclaim, or explicitly preserved item directories.
- Both the `EXPLAIN QUERY PLAN` guard suite (fast pre-gate) and the `100` vs `100,000`-row scale-invariance suite (heavy gate) pass in CI.

### Graduation scope

Per [`D-CT2`](#D-CT2), graduating this design is a **docs-only** change under `docs/`:

- Publish the shipped behavior and decision provenance in `docs/reference/constant-time-critical-paths.md` (and place any unbuilt decided mechanisms in `docs/design/constant-time-critical-paths-remainder.md`).
- Retire `docs/design/constant-time-critical-paths.md` and [`docs/design/constant-time-critical-paths-plan.md`](./constant-time-critical-paths-plan.md) as `status: superseded`, `stage: GRADUATED` redirect stubs (`superseded-by: ../reference/constant-time-critical-paths.md`), and rewrite live inbound Markdown links under `docs/` (including [`docs/roadmap.md`](../roadmap.md) and [`docs/tillr/design-status.md`](../tillr/design-status.md)).
- Do **not** edit Go source files or pack mirrors — specifically leave the historical provenance comment `// Design: docs/design/constant-time-critical-paths.md (Sections 3.3 and 4.2).` in [`tools/tillr/telemetry/control_room.go`](../../tools/tillr/telemetry/control_room.go) and its mirror [`yolo-packs/tillr/files/local/share/tillr/tillr/telemetry/control_room.go`](../../yolo-packs/tillr/files/local/share/tillr/tillr/telemetry/control_room.go) untouched during graduation. Keeping this page as a `GRADUATED` redirect stub preserves that path target; `trackedMarkdown` in [`tools/gate/tree_common.go`](../../tools/gate/tree_common.go) scans only tracked `*.md` files (`git ls-files *.md`), and leaving `tools/tillr/` untouched keeps graduation within docs checks instead of selecting Go module checks such as [`tools/gate/checks/drain-architecture.json`](../../tools/gate/checks/drain-architecture.json) (`"offer": true`, `"reads"` includes `"tools/tillr/"`). Updating Go source comments can happen later alongside a `tools/tillr/` code change.

---

## 6. Open questions

None. See the [Decision Ledger](#decision-ledger).

---

## Decision Ledger

In the ledger below, [`OQ-CT1`](#OQ-CT1) and [`OQ-CT5`](#OQ-CT5) are **owner rulings** (quoted verbatim from 2026-12-09). [`OQ-CT2`](#OQ-CT2), [`OQ-CT3`](#OQ-CT3), [`OQ-CT4`](#OQ-CT4), [`D-CT1`](#D-CT1), [`D-CT2`](#D-CT2), [`D-CT3`](#D-CT3), [`D-CT4`](#D-CT4), and [`D-CT5`](#D-CT5) are **designer's decisions** applying standing operating rulings ([Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)), the accepted [tiered storage design](./tiered-storage-and-event-compaction.md), and standard engineering practice - not owner rulings; the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-CT1"></a>[OQ-CT1](#OQ-CT1) | **Owner ruling:** Build custom Go-side projections or adopt a fast pluggable embedded library / tiny in-process TSDB engine rather than relying on SQLite JSON triggers, choosing the fastest option by engineering benchmark: *"we should absolutely code our own if that's going to be a major speedup or look for libraries. tons of people do stuff like this. or maybe we can use a tiny server ins ide. another pluggable piece I'm sure exists. tons of tsdbs these days."* | 2026-12-09 | [Section 3.1](#31-mechanism-1-incremental-materialized-projections-with-one-writer-discipline) | Yes |
| <a id="OQ-CT2"></a>[OQ-CT2](#OQ-CT2) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and aligned with [tiered storage](./tiered-storage-and-event-compaction.md); owner may overturn):** Route all high-churn telemetry out of `state.db`'s `events` table into the dedicated Tier-2 `.tillr/telemetry.db` (`telemetry_samples` + `telemetry_rollups`), keeping `events` strictly append-only for domain history and using `idx_events_kind_ts` for domain-event time windows (rejected: `DELETE`-based pruning on `events`, which breaks append-only invariants and causes write contention, or duplicate ring-buffer tables inside `state.db`). | 2026-12-11 | [Section 3.3](#33-mechanism-3-covering-and-partial-indexes-plus-bounded-telemetry-storage) | Yes |
| <a id="OQ-CT3"></a>[OQ-CT3](#OQ-CT3) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Track active on-disk lane directories in an indexed SQLite `lane_dirs` table and remove ended item directories promptly after terminal settlement and green-ref containment once no live worker holds them, unless explicitly marked `preserved = 1` (rejected: keeping unbounded ended directories on disk under `.tillr/lanes/archive/`, since durable history belongs in Git and Tier-3 `history.db` + `.tillr/archive/`). | 2026-12-11 | [Section 3.4](#34-mechanism-4-active-set-directory-indexing-and-single-pass-proc-snapshots) | Yes |
| <a id="OQ-CT4"></a>[OQ-CT4](#OQ-CT4) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and aligned with [tiered storage](./tiered-storage-and-event-compaction.md); owner may overturn):** Scope all live Observatory (`tillr-view`) endpoints to active items, materialized projections, and bounded `24h`/`7d` rollups, and require explicit keyset cursor pagination (`before_seq`, `limit` default `50`, max `200`) for historical item, run, and landing archives (rejected: unbounded full-history endpoints cached in RAM, which violates the [Governing invariant](#governing-invariant)). | 2026-12-11 | [Section 3.6](#36-observatory-active-set-defaults-and-keyset-archive-pagination) | Yes |
| <a id="OQ-CT5"></a>[OQ-CT5](#OQ-CT5) | **Owner ruling:** Run the millisecond `EXPLAIN QUERY PLAN` no-full-`SCAN` suite in the fast pre-gate and run the `100k`-row synthetic scale-invariance suite in the heavy gate (rejected: running the `100k`-row fixture in the fast pre-gate on every landing, which adds fixture-generation latency, or running it only as a nightly/manual check, which lets scale regressions land): *"heavy"* | 2026-12-09 | [Section 4.2](#42-synthetic-scale-invariance-tests-100-vs-100000-historical-rows) | Yes |
| <a id="D-CT1"></a>[D-CT1](#D-CT1) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Keep [`tools/tillr-drain/internal/pendingprojection`](../../tools/tillr-drain/internal/pendingprojection/projection.go) as the owner of the normalized schema-v10 `active_item_work` and `active_item_pending_events` tables (landed in `b56b8f21b53d`) and use the existing `store.RegisterAppendHook`, `store.RegisterDDL`, and `store.RegisterTableBackfill` substrate for all `state.db` projections. Have public leaf package `tools/tillr-drain/projections` (registered via [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go)) own `active_item_faults` and `heavy_proof_summary` with independent per-table backfill registrations (`"active_item_faults"` and `"heavy_proof_summary"`), plus the unified one-transaction `projections.Rebuild` entry point that delegates `active_item_work` and `active_item_pending_events` to `pendingprojection.Rebuild` and records only `meta.projection_head_seq` (rejected: replacing `active_item_work` with a denormalized `events_json` blob schema or introducing a parallel `store.RegisterEventProjector` registry and SQL-prefix interception in `store.Tx.Exec`, which collides with live schema-v10 planner reads, drops event `revision`, and complicates leaf-package ownership). | 2026-12-24 | [Section 3.1](#31-mechanism-1-incremental-materialized-projections-with-one-writer-discipline) | Yes |
| <a id="D-CT2"></a>[D-CT2](#D-CT2) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Scope design graduation strictly to Markdown files under `docs/` — retiring this page and [`constant-time-critical-paths-plan.md`](./constant-time-critical-paths-plan.md) as `status: superseded`, `stage: GRADUATED` redirect stubs and rewriting live inbound Markdown links — without editing Go source comments in [`tools/tillr/telemetry/control_room.go`](../../tools/tillr/telemetry/control_room.go) or its pack mirror [`yolo-packs/tillr/files/local/share/tillr/tillr/telemetry/control_room.go`](../../yolo-packs/tillr/files/local/share/tillr/tillr/telemetry/control_room.go) (rejected: rewriting Go comments during graduation, which pulls unrelated `tools/tillr/` Go module checks such as [`tools/gate/checks/drain-architecture.json`](../../tools/gate/checks/drain-architecture.json) into a docs graduation without being required by Markdown citation checks). | 2026-12-24 | [Graduation scope](#graduation-scope) | No |
| <a id="D-CT3"></a>[D-CT3](#D-CT3) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Keep the scale suite's wall-time bound (`2x`, `5 ms` floor) as a failing assertion, and compare the fastest of `20` interleaved samples per store instead of the median of three back-to-back runs (rejected: logging wall time without failing, because the row counter sees only returned rows and would miss a history-sized scan; raising the floor, which hides more real growth and still fails under a longer burst of load; measuring again only after a failure, which lets a second run erase a red result; and process CPU time, which includes the test process's own background work and leaves out time spent waiting on the disk). | 2026-12-25 | [Wall-time sampling](#wall-time-sampling) | No |
| <a id="D-CT4"></a>[D-CT4](#D-CT4) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), answering an operator request; owner may overturn):** Keep the readiness refresh, whenever it runs, as one full run of the one planner ([`D-CT5`](#D-CT5) later limited when it runs), bound each history-sized read on its path to the items being planned, time its lock wait as a separate pass phase, and guard the refresh itself in the heavy scale check (rejected: republishing the pass's earlier plan, which predates the pass's own dispatches and settlements - overturned by [`D-CT5`](#D-CT5) except for an idle loop; replanning only changed items, because one item's answer also depends on its blockers, on backend availability, and on holds, so a partial result could be published as current when it is wrong; a second plan cache, which would need its own invalidation rule while the reads underneath kept growing; and a time limit on the refresh, which would leave the snapshot out of date on exactly the stores that are slow). | 2026-12-25 | [Section 3.7](#37-end-of-pass-readiness-refresh) | No |
| <a id="D-CT5"></a>[D-CT5](#D-CT5) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), answering an operator request; owner may overturn):** Let the snapshot published by a pass's own planning step stand until the next planning step, and plan only for the snapshot just before an idle loop waits. This overturns the part of [`D-CT4`](#D-CT4) that refused to rely on the pass's earlier plan: the status line already shows such a snapshot with its age and never as current (rejected: keeping the second plan on every pass that writes, which repeats the whole planning step to refresh a label; removing it for an idle loop too, which would leave the status line without counts after five minutes; and marking the earlier plan as current after the pass's writes, which would show wrong counts as fresh). | 2026-12-25 | [When the refresh may plan](#when-the-refresh-may-plan) | No |
