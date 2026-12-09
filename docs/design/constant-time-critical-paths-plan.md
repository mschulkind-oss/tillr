---
title: "Constant-time critical paths across tillr: companion plan seed"
status: draft
stage: DESIGN
updated: 2026-12-08
tags: [plan-seed, performance, complexity, sqlite, drain, view, watch, land, gate]
summary: "Implementation-plan seed parked during the constant-time critical-paths design wave. Not a hand-off artifact; waits on OQ-CT1 through OQ-CT5."
depends-on:
  - ./constant-time-critical-paths.md#OQ-CT1
  - ./constant-time-critical-paths.md#OQ-CT2
  - ./constant-time-critical-paths.md#OQ-CT3
  - ./constant-time-critical-paths.md#OQ-CT4
  - ./constant-time-critical-paths.md#OQ-CT5
vantage:
  status-chip: true
---

# Constant-time critical paths across `tillr`: companion plan seed

**Status:** 2026-12-08. Seeded during design; not a hand-off, and incomplete until the design is accepted.

**Precedence:** [The constant-time critical-paths design](./constant-time-critical-paths.md) owns all behavioral and architectural rulings. This seed only parks file-level hints and schema sketches that surfaced during the audit.

---

## 1. Quick wins with zero open-question waits (can slice first once design is accepted)

These fixes require no behavioral change and touch isolated seams:

1. **Hoist `/proc` scan out of the lane-directory loop** (`O(D * P)` to `O(D + P)`):
   - [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go): call `liveRunWorkers` once before the `entries` loop instead of calling `l.dirHasLiveChildProcess` (`tools/tillr-drain/drain/ended_item_lane.go`) per lane and per scratch directory.
2. **Add missing leading-column index on `landings.trunk_after`**:
   - [`tools/tillr-land/schema/ddl/ddl.go`](../../tools/tillr-land/schema/ddl/ddl.go): add `CREATE INDEX IF NOT EXISTS landings_trunk_after ON landings (trunk_after, result);` to fix full table scans in [`tools/tillr-land/land/proof.go`](../../tools/tillr-land/land/proof.go) and [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go).
3. **Bound Git history walks**:
   - [`tools/tillr-drain/heavyrun/watermarks.go`](../../tools/tillr-drain/heavyrun/watermarks.go) (`DeriveGlobalGreen`): bound `git rev-list --first-parent` to `oldGreen..trunkRef` when `oldGreen` is an ancestor of `trunkRef`, falling back to pairwise `git merge-base --is-ancestor`.
   - [`tools/tillr-drain/heavyrun/heavy_rebase.go`](../../tools/tillr-drain/heavyrun/heavy_rebase.go) (`RebasedLanding`): bound `git rev-list --first-parent` to `greenCommit..tip` (or `lostTip` merge-base) and narrow the `landings` query to the unproved window.
   - [`tools/tillr-cli/operator_brief.go`](../../tools/tillr-cli/operator_brief.go): add `--max-count=1000` to the unbounded `git rev-list --count` fallback.
4. **Add partial and covering indexes on active tables**:
   - [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go): `items_active(state, rank, item_id) WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere')`.
   - [`tools/tillr-run/schema/ddl/ddl.go`](../../tools/tillr-run/schema/ddl/ddl.go): `runs_live(state, run_id, item_id, lane_id) WHERE state NOT IN ('finished', 'failed', 'interrupted', 'reaped', 'cancelled')`.
   - [`tools/tillr/watch/eval.go`](../../tools/tillr/watch/eval.go): indexes on `alert_episodes(state)` (partial `WHERE state != 'resolved'`), `alert_episodes(silence_id) WHERE silence_id IS NOT NULL`, and `alert_episodes(settlement_state, state) WHERE settlement_state != 'settled'`.
   - [`tools/tillr/statepartition/snapshot.go`](../../tools/tillr/statepartition/snapshot.go): update `ReadSnapshot` queries to use the active/live partial indexes and avoid scanning terminal `items`, finished `runs`, settled `read_only_runs`, and historical `landings`.

---

## 2. Slices waiting on open questions

### Slice A: Materialized active projections and rebuild verb

Blocked on [`OQ-CT1`](./constant-time-critical-paths.md#OQ-CT1) (Go write-transaction helpers vs SQLite triggers).

- Target tables: `active_item_work`, `active_item_faults`, `heavy_proof_summary`, `control_room_rollups`.
- Callers to migrate off full `events` folds:
  - [`tools/tillr-drain/internal/planner/pass.go`](../../tools/tillr-drain/internal/planner/pass.go) (`ReadPendingHistory`) and [`pending_cache.go`](../../tools/tillr-drain/internal/planner/pending_cache.go) (evict `Done == true` items from warm cache).
  - [`tools/tillr-drain/readiness/readiness.go`](../../tools/tillr-drain/readiness/readiness.go) (`readRefusals`, `readRetryAcks`, verdict scan).
  - [`tools/tillr-drain/faults/read.go`](../../tools/tillr-drain/faults/read.go) (`Read`, `ReadForItems`).
  - [`tools/tillr/statepartition/snapshot.go`](../../tools/tillr/statepartition/snapshot.go) (active `item.conflict` lookup).
  - [`tools/tillr-store/`](../../tools/tillr-store/): add `tillr-store rebuild-projections` and wire migration backfill in [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go).

### Slice B: High-churn telemetry ring tables and watch window reads

Blocked on [`OQ-CT2`](./constant-time-critical-paths.md#OQ-CT2) (bounded ring-buffer tables vs `events` retention pruning).

- High-churn kinds to check: `drain.process-cpu`, `drain.read-face-timing`, `drain.loop-pass`, `drain.lane-cpu`, `drain.heavy-progress`, `drain.heartbeat`, and legacy `run.child-session`.
- Callers to update:
  - [`tools/tillr/watch/tillr_source.go`](../../tools/tillr/watch/tillr_source.go) (`ReadWindow`, `Project`) and [`tools/tillr/watch/eval.go`](../../tools/tillr/watch/eval.go) (replace `math.MinInt64` full-history `ReadWindow`).
  - [`tools/tillr/event/append.go`](../../tools/tillr/event/append.go) (if `(kind, ts, seq)` index is needed on `events`).
  - [`tools/tillr-view/control_room.go`](../../tools/tillr-view/control_room.go) and [`control_room_metrics.go`](../../tools/tillr-view/control_room_metrics.go).

### Slice C: Active lane directory indexing

Blocked on [`OQ-CT3`](./constant-time-critical-paths.md#OQ-CT3) (immediate removal vs `active/` + `archive/` split).

- Callers to migrate off `os.ReadDir(laneRoot)`:
  - [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go) (`collectIdleWorktrees`).
  - [`tools/tillr-drain/drain/ended_item_lane.go`](../../tools/tillr-drain/drain/ended_item_lane.go) (`reclaimEndedItemLanes`).
  - [`tools/tillr-drain/internal/worktreebudget/budget.go`](../../tools/tillr-drain/internal/worktreebudget/budget.go) (`MeasureLaneRoot`).
  - [`tools/tillr-drain/internal/boundary/plain.go`](../../tools/tillr-drain/internal/boundary/plain.go) (`TakePlainSnapshot`).
  - [`tools/tillr-cli/operator_brief.go`](../../tools/tillr-cli/operator_brief.go).

### Slice D: Observatory active-set defaults and cursor pagination

Blocked on [`OQ-CT4`](./constant-time-critical-paths.md#OQ-CT4) (cursor-paginated archives vs cached full history).

- Callers to check in [`tools/tillr-view/`](../../tools/tillr-view/):
  - `serveread.go`, `lanes.go`, `split.go`, `disabled_tests.go` (unbounded `SELECT ... FROM items`).
  - `running_work.go`, `running.go`, `waiting_conflict.go`, `landings.go`, `landing_calls.go`, `usage.go`, `worker_records.go`.
- Also check [`tools/tillr-item/item/`](../../tools/tillr-item/item/): `order_places.go`, `reconcile.go`, `followups.go`, `sync.go`.

### Slice E: Principle Zero regression guards

Blocked on [`OQ-CT5`](./constant-time-critical-paths.md#OQ-CT5) (fast pre-gate vs heavy gate placement for `100k`-row scale-invariance suite).

- Expand `EXPLAIN QUERY PLAN` coverage modeled on [`tools/tillr/store/events_index_test.go`](../../tools/tillr/store/events_index_test.go) across all critical-path packages.
- Add synthetic `100` vs `100,000`-row scale-invariance harness checking row-read counters, `/proc` scan counts, `ReadDir` entry counts, and bounded wall-time ratios.

---

## 3. Notes for the future planner

- Verify whether `tools/tillr/store/eventcache.go` (`CacheCommittedEvents`) and `narrowcache.go` (`CacheSelectedEvents`) can be simplified or retired once hot callers move to materialized projections and `seq > last_seq` cursors.
- Check `tools/tillr-watch/store_tables.go` vs `tools/tillr-item/schema/watch_reader.go` for duplicated `items` table readers that should share one active-set query helper.
- Check `tools/tillr-view/worker_records.go` (`readWorkerRecordsOfItem`) to confirm whether `run.progress`, `run.children-recorded`, and `run.observation-error` always set `object_id = run_id` so the `json_extract(payload, '$.item_id')` fallback can be deleted safely.
