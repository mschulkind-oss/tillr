---
title: "Constant-time critical paths across tillr: implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-24
planning-actions: none
depends-on:
  - ./constant-time-critical-paths.md
summary: "Implementation plan re-surveyed against ce3e85189473323ec1e0b05d5e91c3fd1a70ec57 for the remaining history-scaled planner, state, filesystem, Git, Observatory, and regression-guard work, beginning with profile-first attribution of the 2026-12-22 slow-plan incident."
tags: [plan, performance, complexity, sqlite, drain, view, watch, land, gate]
vantage:
  status-chip: true
---

# Constant-time critical paths across `tillr`: implementation plan

**Design:** [`constant-time-critical-paths.md`](./constant-time-critical-paths.md)
**Tree re-surveyed at:** `ce3e85189473323ec1e0b05d5e91c3fd1a70ec57` (2026-12-23); `ct1` projection ownership reconciled at `b56b8f21b53d` (2026-12-24)

The re-survey found partial `ct1` progress (`active_item_work` / `active_item_pending_events` in `b56b8f21b53d` and `control_room_rollups` in `a876ff84993d`), while `active_item_faults`, `heavy_proof_summary`, unified `projections.Rebuild` / `tillr-store rebuild-projections`, readiness and fault reader cutovers, `statepartition.ReadSnapshot` active-set selection, active lane directory indexing, bounded Git walks, and full Observatory pagination remain open.

All parent decisions ([`OQ-CT1`](./constant-time-critical-paths.md#OQ-CT1) through [`OQ-CT5`](./constant-time-critical-paths.md#OQ-CT5) and [`D-CT1`](./constant-time-critical-paths.md#D-CT1)) are settled. This plan introduces no behavioral ruling; it orders the remaining work and records which historical audit findings have already moved.

## Ground truth on HEAD

- `b56b8f21b53d` landed schema-v10 `active_item_work` and `active_item_pending_events` in [`tools/tillr-drain/internal/pendingprojection/projection.go`](../../tools/tillr-drain/internal/pendingprojection/projection.go) (maintained via `store.RegisterAppendHook` and registered through [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go)) and cut over cold `ReadPendingHistory` in [`tools/tillr-drain/internal/planner/pass.go`](../../tools/tillr-drain/internal/planner/pass.go) to `pendingprojection.ReadEvents`. Per [`D-CT1`](./constant-time-critical-paths.md#D-CT1), `active_item_faults`, `heavy_proof_summary`, and unified `projections.Rebuild` belong in the public leaf package `tools/tillr-drain/projections` alongside `pendingprojection`, without replacing `active_item_work`.
- `a876ff84993d` landed telemetry-owned `control_room_rollups` in `telemetry.db` (`tools/tillr/telemetry/control_room.go`, `tools/tillr-drain/internal/telemetrydb/telemetrydb.go`, and `tools/tillr-view/control_room_metrics.go`). `active_item_faults`, `heavy_proof_summary` (and `tools/tillr-view/control_room.go` heavy-proof reads), readiness/fault reader cutovers, `tillr-store rebuild-projections`, and the `100` vs `100,000` cold-planner fixture remain unlanded.
- The general event cache is no longer the whole-log implementation: `store.CacheSelectedEvents` in [`narrowcache.go`](../../tools/tillr/store/narrowcache.go) bounds retained bytes per store and key and reads committed deltas. Cold selected histories and consumers that still request all rows of a historical kind therefore remain in scope only where profiling demonstrates them on a critical path.
- `items_active` and `runs_live` indexes already exist in the item and run schemas. `statepartition.ReadSnapshot` still selects all `items`, all `runs` before filtering live states in Go, all `read_only_runs`, and all `landings` in its reconciler snapshot; the existing indexes are not yet sufficient for the snapshot's read shape.
- Tier-2 `telemetry.db` is implemented and watch reads merge it with `state.db`. The current migration covers `drain.loop-pass`, `drain.process-cpu`, `drain.read-face-timing`, `drain.lane-cpu`, and other listed telemetry kinds; preserve the tiered-storage design's distinction between high-frequency telemetry and domain-durable `drain.heavy-progress`. The 2026-12-22 finding does not prove which store operation is slow.
- Active-lane directory indexing does not exist. Critical drain and boundary code still calls `os.ReadDir(l.cfg.LaneRoot)` or `os.ReadDir(absLaneRoot)` in worktree collection, ended-item reclamation, start coordination, worktree budgeting cache misses, and boundary snapshots.
- `DeriveGlobalGreen` still requests `git rev-list --first-parent <trunkRef>` and `RebasedLanding` still walks the full first-parent line and scans landed rows. `operator_brief.go` still needs a bounded fallback for unproved commit counts.
- Observatory and watch have partial-index coverage and some bounded telemetry reads, but live and archive endpoints still contain unbounded historical reads and raw-event folds. The fast event-index plan tests do not yet constitute the repository-wide critical-query registry or the `100` versus `100,000` scale-invariance suite required by [`OQ-CT5`](./constant-time-critical-paths.md#OQ-CT5).

## 2026-12-22 incident and attribution boundary

Alert `alrt-53b8d4bf096e31739cf35611ca0fe312` recorded three passes over `120000 ms` in one hour, with the latest `121200 ms`, `plan 87174 ms`, wake cursor `through_seq 398563`, and approximately `181%` cumulative CPU for live PID `4738`. CPU-heavy planner work is probable; the split between own CPU, SQLite/store operations, Git subprocesses, and child waiting is unknown. Profile before assigning a projection, cache, SQL, or Git fix to that incident.

`item-request-4e665e97cd` owns idle-CPU and heartbeat-cache implementation. This plan neither treats idle-loop policy as a new product nor adds heartbeat caching, throttling, or a second cache mechanism.

## Task ordering

- `ct0` profiles the slow-pass incident and produces reusable work counters/timing boundaries.
- `ct1` builds and maintains all four materialized projections, including bounded heavy-proof and Control Room summaries, then removes the planner's remaining cold history fold if `ct0` confirms that seam or the existing audit's work-bound requirement independently requires it.
- `ct2` converts state reconciliation and active-table readers to indexed active-set queries.
- `ct3` owns filesystem active-set indexing; keep it separate from idle-CPU behavior.
- `ct4` bounds Git history walks and can proceed independently after the baseline profile.
- `ct5` moves Observatory live reads to projections/indexed active state and archives to keyset pages.
- `ct6` adds the mechanical complexity gates last so they cover the resulting critical paths rather than the pre-migration shapes.

## Tasks

### Task ct0: Profile the slow planner pass and establish reusable attribution boundaries

Measure the 2026-12-22 slow-pass shape with a focused reproduction or representative synthetic store before changing a suspected algorithm. Attribute wall time within `plan` to own CPU, selected-event and table reads, Git subprocess execution, child-process waiting, and serialization/copying; keep row and event counts alongside timing. If supported tooling cannot recover the live raw samples, add a targeted diagnostic/profiling path for this investigation rather than inferring a root cause from cumulative CPU. Do not modify idle-heartbeat semantics or absorb `item-request-4e665e97cd` scope.

- **Seat:** `tricky`
- **After:** none
- **Waits on questions:** none
- **Criteria:**
  - **c1:** A repeatable test, benchmark, or trace captures per-seam elapsed time and deterministic work counts for the planner hot path and labels unsupported measurements explicitly; no conclusion relies only on the alert's aggregate `plan` or cumulative process CPU fields.
  - **c2:** The evidence distinguishes CPU, SQLite/store, Git, and child-wait time well enough to select or reject `ct1` as the response to this incident, while the design and existing `O(1)` / `O(delta)` / `O(active)` requirements remain authoritative independent of that incident.
  - **c3:** The work neither changes heartbeat-cache behavior nor duplicates the idle-CPU implementation owned by `item-request-4e665e97cd`.
  - **c4:** Targeted tests and the profiling command pass; failures discovered in unrelated suites are reported and not hidden by a broad rerun.

### Task ct1: Build bounded projections and replace cold pending-history folds

Implement the [`OQ-CT1`](./constant-time-critical-paths.md#OQ-CT1) and [`D-CT1`](./constant-time-critical-paths.md#D-CT1) projection mechanism. Preserve [`tools/tillr-drain/internal/pendingprojection`](../../tools/tillr-drain/internal/pendingprojection/projection.go)'s normalized schema-v10 `active_item_work` and `active_item_pending_events` tables (landed in `b56b8f21b53d`); add `active_item_faults` and `heavy_proof_summary` in the public leaf package `tools/tillr-drain/projections` using `store.RegisterDDL`, independent per-table `store.RegisterTableBackfill` registrations (`"active_item_faults"` and `"heavy_proof_summary"`), and `store.RegisterAppendHook` (registered via [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go)); maintain `control_room_rollups` in `telemetry.db` alongside `telemetry_samples` *(landed in `a876ff84993d`)*. Expose unified `projections.Rebuild` (delegating `active_item_work` and `active_item_pending_events` to `pendingprojection.Rebuild` and recording only `meta.projection_head_seq` in one `state.db` transaction), wire `tillr-store rebuild-projections`, migrate `tools/tillr-view/control_room.go` to read `heavy_proof_summary` without replaying unbounded history, and migrate remaining readiness and fault readers off fresh full-history folds. `heavy_proof_summary` owns the current proof state and a bounded ring of the last `50` completed durations; `control_room_rollups` owns exactly the fixed `24` hourly and `7` daily efficiency buckets. Retain the selected-event cache for genuine delta readers, evict terminal items from warm in-memory state, and preserve store-replacement cursor reset semantics.

- **Seat:** `tricky`
- **After:** ct0
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Cold `ReadPendingHistory`, readiness, and fault reads visit only indexed active rows or `seq > last_seq` deltas; no reader reconstructs active state from `seq = 0` over terminal pending history.
  - **c2:** The database boundary is explicit: `active_item_work`, `active_item_faults`, and `heavy_proof_summary` live in `state.db`, while `control_room_rollups` lives in `telemetry.db` with `telemetry_samples`. Every source write updates its affected projection in the same SQLite database transaction, including the telemetry sample and rollup writes; targeted tests cover rollback parity, terminal-row eviction, empty-store behavior, and store-replacement reset. No implementation makes a cross-database consistency claim, and no state-store watermark is used as proof that telemetry rows were applied.
  - **c3:** `heavy_proof_summary` retains current in-flight proof state and only the last `50` completed durations, and `control_room_rollups` retains only the fixed `24` hourly and `7` daily buckets; tests cover ring rotation, bucket boundaries, and empty stores without replaying unbounded history.
  - **c4:** First writable migration and `tillr-store rebuild-projections` deterministically rebuild the `state.db` projections in one state transaction and the telemetry-owned `control_room_rollups` in one `telemetry.db` transaction. Rebuild commits are separate across the two databases, but each commit includes its source scan, projection replacement, and database-local watermark: `projection_head_seq` in `state.db` and `control_room_rollup_sample_id` in `telemetry.db`. Tests cover empty and mixed stores, rebuild idempotence, crash between the two commits, and repeatable recovery to both recorded watermarks without a cross-database transaction or a state-store watermark standing in for telemetry progress.
  - **c5:** Projections use Go-side helpers or a benchmark-justified embedded engine, never SQLite JSON triggers, and the work adds no duplicate telemetry ring buffer inside `state.db`.
  - **c6:** The `ct0` counters and a `100` versus `100,000` historical planner fixture show active-state or delta-bounded work; relevant planner, store, telemetry, and `tillr-store` targeted tests pass and verify every projection's bounded size.

### Task ct2: Make state reconciliation and active-table reads active-set indexed

Use the existing `items_active` and `runs_live` partial indexes, add the missing active predicates and indexes required for `read_only_runs`, active holds, unsettled episodes, and landing lookups, and rewrite `statepartition.ReadSnapshot`, item/watch projectors, and direct active readers so terminal rows are never scanned. Preserve point lookups needed to explain a recently referenced terminal item.

- **Seat:** `build`
- **After:** ct0
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `ReadSnapshot` returns equivalent live state while selecting non-terminal items and live runs directly, not loading all rows and filtering in Go; historical `landings` reads are replaced by scoped active-item receipts or indexed point lookups.
  - **c2:** `tools/tillr-land`, item/watch projectors, and alert status use the required leading-column or partial indexes, including an index for `landings.trunk_after` leading the lookup columns.
  - **c3:** `EXPLAIN QUERY PLAN` targeted tests name the intended indexes and parity tests cover active, terminal, empty, and legacy-schema stores.

### Task ct3: Index active lane directories and remove root-wide filesystem walks

Introduce and migrate the `lane_dirs` active-directory index, stage and reclaim its rows synchronously with lane lifecycle changes, and migrate worktree collection, ended-lane reclamation, worktree-budget cache misses, boundary snapshots, start coordination, and operator brief directory accounting away from root-wide `ReadDir`/walks. Reconcile missing directories as already reclaimed and handle preserved lanes explicitly.

- **Seat:** `tricky`
- **After:** ct0
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every critical lane operation enumerates indexed active or pending-reclaim rows; a one-time existing-store reconciliation backfill is deterministic and `ENOENT` deletes stale index rows without faulting the loop.
  - **c2:** Ended directories are removed promptly after terminal settlement and required green-ref containment unless `preserved = 1`; retention semantics and live-worker protection retain the existing safety boundary.
  - **c3:** Tests pin row/entry counts that remain flat as historical root-directory entries grow and a single `/proc` snapshot is reused per sweep.
  - **c4:** No idle-loop/heartbeat cache or policy is added; this slice changes lane-directory enumeration and reclamation only.

### Task ct4: Bound first-parent Git history walks

Rewrite global-green derivation to walk `oldGreen..trunkRef` when the old green is a valid ancestor, with an `O(checks)` merge-ancestor fallback only when no usable lower bound exists. Bound rebased-landing detection to the rewrite window and the relevant unproved landing rows, and cap the operator-brief fallback count with a displayed `1000+` sentinel.

- **Seat:** `build`
- **After:** ct0
- **Waits on questions:** none
- **Criteria:**
  - **c1:** No changed critical-path function executes unbounded `git rev-list <tip>`; successful normal paths use a lower revision or an explicit maximum.
  - **c2:** Rebased trunks, absent green refs, gone commit objects, and no-match cases retain existing outcomes, and targeted tests prove the bounded commands and row windows.
  - **c3:** The operator-facing `1000+` case is explicit and no exact whole-history count is claimed when the command is capped.

### Task ct5: Make live Observatory reads active-set bounded and historical reads keyset paginated

Migrate live Control Room, Queue, Running, Waiting, lane, split, and disabled-test reads to active projections/indexes and bounded `telemetry.db` rollups. Replace historical item, run, and landing lists with keyset cursors (`before_seq`, `limit`, default `50`, maximum `200`, empty `next_cursor` at exhaustion), and look up worker records through known `run_id` object indexes instead of payload scans.

- **Seat:** `build`
- **After:** ct1, ct2
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Live endpoints never scan terminal item histories, full `events`, full `landings`, or `history.db`; their reads are active-set or fixed-bucket bounded and preserve current visible live-state semantics.
  - **c2:** Every historical archive page uses keyset pagination and validates/clamps limits, with deterministic empty-page and cursor-past-oldest behavior.
  - **c3:** Worker-record lookup uses `events_by_object` for the item's known run IDs; no `json_extract(payload, '$.item_id')` payload scan remains on that critical path.
  - **c4:** Targeted `tillr-view` and `tillr-item` tests, index-plan assertions, and JSON/text contract tests pass without weakening existing output contracts.

### Task ct6: Add Principle Zero query and scale-invariance regression guards

Create the repository-wide critical-query registry required by [`OQ-CT5`](./constant-time-critical-paths.md#OQ-CT5), assert no unbounded `SCAN` or avoidable history-sized sort on critical tables, and add the synthetic `100` versus `100,000` work fixture across planner, reconciliation, lane filesystem, watch, Observatory, and landing proof paths. Put the millisecond query-plan checks in the fast gate and the synthetic scale suite in the heavy gate.

- **Seat:** `build`
- **After:** ct1, ct2, ct3, ct4, ct5
- **Waits on questions:** none
- **Criteria:**
  - **c1:** The query registry covers the migrated critical SQL in `tools/tillr/`, `tools/tillr-drain/`, `tools/tillr-view/`, `tools/tillr-watch/`, `tools/tillr-item/`, and `tools/tillr-land/`; failures identify the query and plan step.
  - **c2:** Deterministic row/entry counters are the hard assertion for equivalent active state at `100` and `100,000` historical rows; the wall-time ratio is secondary, uses at most the designed `2x` bound, and applies the `5 ms` floor in the heavy suite only.
  - **c3:** Gate registrations place the plan suite in fast pre-gate and the synthetic scale suite in the heavy gate, with no whole-module wrapper added to a lane criterion.
  - **c4:** Targeted fast guard tests and the named heavy scale test pass, and touched Go mirrors are synchronized with `just pack-sync` in each implementation commit.
