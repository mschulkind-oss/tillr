---
title: "Constant-time critical paths across tillr: companion plan seed"
status: draft
stage: DESIGN
updated: 2026-12-11
tags: [plan-seed, performance, complexity, sqlite, drain, view, watch, land, gate]
summary: "Implementation-plan seed parked during the constant-time critical-paths design wave. All design decisions (OQ-CT1 through OQ-CT5) are now settled; ready for the plan seat to survey HEAD and promote into a DECIDED implementation plan."
depends-on:
  - ./constant-time-critical-paths.md
vantage:
  status-chip: true
---

# Constant-time critical paths across `tillr`: companion plan seed

**Status:** 2026-12-11. Seeded during design; all parent design decisions ([`OQ-CT1`](./constant-time-critical-paths.md#OQ-CT1) through [`OQ-CT5`](./constant-time-critical-paths.md#OQ-CT5)) are settled in the [Decision Ledger](./constant-time-critical-paths.md#decision-ledger). Ready for the `plan` seat to survey `HEAD` and write the completed `DECIDED` implementation plan.

**Precedence:** [The constant-time critical-paths design](./constant-time-critical-paths.md) owns all behavioral and architectural rulings. This seed only parks file-level hints and schema sketches that surfaced during the audit.

---

## 1. Already landed on trunk since the initial audit (`c69af0f8` to `bc43aaf041a8`)

Do not re-implement these; verify and build on them when completing the plan:

- **Single-pass `/proc` snapshot in `collectIdleWorktrees` and warm caches** (`a47ef7958`): `liveChildProcessChecker` in [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), `MeasureLaneRoot` cache in [`tools/tillr-drain/internal/worktreebudget/cache.go`](../../tools/tillr-drain/internal/worktreebudget/cache.go), and `faults.Read` cache in [`tools/tillr-drain/faults/cache.go`](../../tools/tillr-drain/faults/cache.go).
- **`events` covering indexes and scoped conflict/hot reads** (`c518fd761`, `1fdb75550`, `7ce7f6e51`): `idx_events_object_kind_seq`, `idx_events_kind_seq`, `idx_events_kind_ts`, and `idx_events_payload_run_id` in [`tools/tillr/event/append.go`](../../tools/tillr/event/append.go); scoped conflict reads in [`tools/tillr/statepartition/snapshot.go`](../../tools/tillr/statepartition/snapshot.go); scoped hot reads in [`tools/tillr-drain/readiness/readiness.go`](../../tools/tillr-drain/readiness/readiness.go) and [`tools/tillr-drain/faults/read.go`](../../tools/tillr-drain/faults/read.go).
- **Initial Tier-2 `.tillr/telemetry.db` and bounded watch windows** (`af13db1d6`, `cc0042d09`): [`tools/tillr-drain/internal/telemetrydb/telemetrydb.go`](../../tools/tillr-drain/internal/telemetrydb/telemetrydb.go) and [`tools/tillr/watch/telemetry_source.go`](../../tools/tillr/watch/telemetry_source.go) (routing `drain.process-cpu`, `drain.tmp-usage`, `drain.loop-pass`, and `drain.system-cpu`).

---

## 2. Quick wins (unblocked)

These fixes touch isolated seams with zero cross-tier dependencies:

1. **Add missing leading-column index on `landings.trunk_after`**:
   - [`tools/tillr-land/schema/ddl/ddl.go`](../../tools/tillr-land/schema/ddl/ddl.go): add `CREATE INDEX IF NOT EXISTS landings_trunk_after ON landings (trunk_after, result);` to fix full table scans in [`tools/tillr-land/land/proof.go`](../../tools/tillr-land/land/proof.go) and [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go).
2. **Bound Git history walks**:
   - [`tools/tillr-drain/heavyrun/watermarks.go`](../../tools/tillr-drain/heavyrun/watermarks.go) (`DeriveGlobalGreen`): bound `git rev-list --first-parent` to `oldGreen..trunkRef` when `oldGreen` is an ancestor of `trunkRef`, falling back to pairwise `git merge-base --is-ancestor`.
   - [`tools/tillr-drain/heavyrun/heavy_rebase.go`](../../tools/tillr-drain/heavyrun/heavy_rebase.go) (`RebasedLanding`): bound `git rev-list --first-parent` to `greenCommit..tip` (or `lostTip` merge-base) and narrow the `landings` query to the unproved window.
   - [`tools/tillr-cli/operator_brief.go`](../../tools/tillr-cli/operator_brief.go): add `--max-count=1000` to the unbounded `git rev-list --count` fallback.
3. **Add partial and covering indexes on active tables**:
   - [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go): `items_active(state, rank, item_id) WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere')`.
   - [`tools/tillr-run/schema/ddl/ddl.go`](../../tools/tillr-run/schema/ddl/ddl.go): `runs_live(state, run_id, item_id, lane_id) WHERE state NOT IN ('finished', 'failed', 'interrupted', 'reaped', 'cancelled')`.
   - [`tools/tillr/watch/eval.go`](../../tools/tillr/watch/eval.go): indexes on `alert_episodes(state)` (partial `WHERE state != 'resolved'`), `alert_episodes(silence_id) WHERE silence_id IS NOT NULL`, and `alert_episodes(settlement_state, state) WHERE settlement_state != 'settled'`.
   - [`tools/tillr/statepartition/snapshot.go`](../../tools/tillr/statepartition/snapshot.go): update `ReadSnapshot` queries to use the active/live partial indexes and avoid scanning terminal `items`, finished `runs`, settled `read_only_runs`, and historical `landings`.

---

## 3. Main slices (all design decisions settled)

### Slice A: Materialized active projections and rebuild verb

Settled by [`OQ-CT1`](./constant-time-critical-paths.md#OQ-CT1) (Go write-transaction helpers or benchmark-selected embedded library, never SQLite JSON triggers).

- Target tables: `active_item_work`, `active_item_faults`, `heavy_proof_summary`, `control_room_rollups`.
- Callers to migrate off full `events` folds:
  - [`tools/tillr-drain/internal/planner/pass.go`](../../tools/tillr-drain/internal/planner/pass.go) (`ReadPendingHistory`) and [`pending_cache.go`](../../tools/tillr-drain/internal/planner/pending_cache.go) (evict `Done == true` items from warm cache).
  - [`tools/tillr-drain/readiness/readiness.go`](../../tools/tillr-drain/readiness/readiness.go) (`readRefusals`, `readRetryAcks`, verdict scan).
  - [`tools/tillr-drain/faults/read.go`](../../tools/tillr-drain/faults/read.go) (`Read`, `ReadForItems`).
  - [`tools/tillr/statepartition/snapshot.go`](../../tools/tillr/statepartition/snapshot.go) (active `item.conflict` lookup).
  - [`tools/tillr-store/`](../../tools/tillr-store/): add `tillr-store rebuild-projections` and wire migration backfill in [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go).

### Slice B: Coordinate remaining telemetry migration with Tier-2 `telemetry.db`

Settled by [`OQ-CT2`](./constant-time-critical-paths.md#OQ-CT2) (route remaining high-churn telemetry to `.tillr/telemetry.db`; do not create duplicate ring tables in `state.db`).

- Coordinate directly with [Tiered storage and semantic event compaction plan](./tiered-storage-and-event-compaction-plan.md) (`ts1`–`ts3`) so `drain.read-face-timing`, `drain.lane-cpu`, `drain.heavy-progress`, `drain.heartbeat`, and `drain.fast-gate-timing` move cleanly onto `telemetry.db` and `control_room.go` / `control_room_metrics.go` read rollups rather than raw `events`.

### Slice C: Active lane directory indexing (`lane_dirs`)

Settled by [`OQ-CT3`](./constant-time-critical-paths.md#OQ-CT3) (SQLite `lane_dirs` index + prompt removal of ended directories after terminal settlement and green-ref containment unless `preserved = 1`).

- Callers to migrate off `os.ReadDir(laneRoot)`:
  - [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go) (`collectIdleWorktrees`).
  - [`tools/tillr-drain/drain/ended_item_lane.go`](../../tools/tillr-drain/drain/ended_item_lane.go) (`reclaimEndedItemLanes`).
  - [`tools/tillr-drain/internal/worktreebudget/budget.go`](../../tools/tillr-drain/internal/worktreebudget/budget.go) (`MeasureLaneRoot`).
  - [`tools/tillr-drain/internal/boundary/plain.go`](../../tools/tillr-drain/internal/boundary/plain.go) (`TakePlainBoundary`).
  - [`tools/tillr-cli/operator_brief.go`](../../tools/tillr-cli/operator_brief.go).

### Slice D: Observatory active-set defaults and keyset cursor pagination

Settled by [`OQ-CT4`](./constant-time-critical-paths.md#OQ-CT4) (live views strictly active-set + 24h/7d rollups; archive endpoints require keyset pagination `before_seq` / `limit` default `50`, max `200`).

- Callers to update in [`tools/tillr-view/`](../../tools/tillr-view/):
  - `serveread.go`, `lanes.go`, `split.go`, `disabled_tests.go` (unbounded `SELECT ... FROM items`).
  - `running_work.go`, `running.go`, `waiting_conflict.go`, `landings.go`, `landing_calls.go`, `usage.go` (add explicit `spend_status` on `runs`), `worker_records.go` (query via `events_by_object` by `run_id`, removing `json_extract(payload, '$.item_id')`).
- Also check [`tools/tillr-item/item/`](../../tools/tillr-item/item/): `order_places.go`, `reconcile.go`, `followups.go`, `sync.go`.

### Slice E: Principle Zero regression guards

Settled by [`OQ-CT5`](./constant-time-critical-paths.md#OQ-CT5) (`EXPLAIN QUERY PLAN` no-full-`SCAN` suite in fast pre-gate; `100` vs `100,000`-row scale-invariance suite in heavy gate).

- Expand `EXPLAIN QUERY PLAN` coverage modeled on [`tools/tillr/store/events_index_test.go`](../../tools/tillr/store/events_index_test.go) across all critical-path packages.
- Add synthetic `100` vs `100,000`-row scale-invariance harness checking row-read counters, `/proc` scan counts, `ReadDir` entry counts, and bounded wall-time ratios (`2x`, `5 ms` floor).

---

## 4. Notes for the future planner

- Verify whether `tools/tillr/store/eventcache.go` (`CacheCommittedEvents`) and `narrowcache.go` (`CacheSelectedEvents`) can be simplified or retired once hot callers move to materialized projections and `seq > last_seq` cursors.
- Check `tools/tillr-watch/store_tables.go` vs `tools/tillr-item/schema/watch_reader.go` for duplicated `items` table readers that should share one active-set query helper.
- Check `tools/tillr-view/worker_records.go` (`readWorkerRecordsOfItem`) to confirm whether `run.progress`, `run.children-recorded`, and `run.observation-error` always set `object_id = run_id` so the `json_extract(payload, '$.item_id')` fallback can be deleted safely.
- When promoting this seed to `stage: DECIDED`, remember `planning-actions: none`, `depends-on: [constant-time-critical-paths.md]`, `## Tasks` with `### Task <local_id>: <Title>`, `- **Criteria:**`, and `- **Waits on questions:** none`.
