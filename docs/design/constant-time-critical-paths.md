---
title: "Constant-time critical paths across tillr: eliminating history-scaled queries, walks, and folds"
status: draft
stage: DESIGN
updated: 2026-12-09
tags: [design, performance, complexity, sqlite, drain, view, watch, land, gate]
summary: "Comprehensive algorithmic complexity audit across all tillr critical paths and the target architecture to make every hot scheduling, reconciliation, watch, landing, and Observatory path O(1) or O(delta) in historical size, backed by mechanical EXPLAIN QUERY PLAN and scale-invariance guards."
next: "Rule OQ-CT2, OQ-CT3, and OQ-CT4 to settle telemetry retention, lane-directory indexing, and Observatory archive pagination; OQ-CT1 and OQ-CT5 were settled on 2026-12-09."
vantage:
  status-chip: true
---

# Constant-time critical paths across `tillr`: eliminating history-scaled queries, walks, and folds

**Status:** 2026-12-08. Nothing built. Audit verified against the repository tree at commit `c69af0f8`.

> **In short.** Too many `tillr` critical paths still scale with total repository history (all events ever written, all landed items, all historical `.tillr/lanes/` directories, or all commits on `main`) instead of active work or recent deltas. Moving every hot path onto incremental projections, cursor-based delta reads, bounded telemetry storage, active-set directory indexes, and bounded Git walks makes runtime independent of store age, and mechanical `EXPLAIN QUERY PLAN` plus synthetic `100k`-row scale-invariance tests prevent regressions from ever landing again.

**Why it matters.** A store that runs fast on day one slows down linearly or quadratically as items land, events pile up into the millions, and `.tillr/lanes/` accumulates thousands of historical directories, burning CPU, holding SQLite read snapshots open during checkpoints, and starving the drain loop.

**The shape.** Five mechanisms across SQLite, the filesystem, and Git: incremental materialized projections, `O(delta)` cursor readers, covering indexes with bounded telemetry rings, active-set lane directory tracking with single-pass `/proc` snapshots, and bounded Git revision walks, all pinned by Principle Zero regression guards.

**Cost.** Adds schema migrations (indexes, projection tables, and optional telemetry ring tables), a deterministic projection rebuild path, explicit archive pagination for historical Observatory reads, and two new automated test suites.

**Start at** [Section 2](#2-complexity-inventory-verified-wrong-scaling-offenders) for the verified audit, then [Section 3](#3-target-architecture-five-mechanisms-for-o1-and-odelta-critical-paths) and [Section 4](#4-principle-zero-mechanical-regression-guards).

**Needs your ruling:** [`OQ-CT2`](#OQ-CT2), [`OQ-CT3`](#OQ-CT3), [`OQ-CT4`](#OQ-CT4). ([`OQ-CT1`](#OQ-CT1) and [`OQ-CT5`](#OQ-CT5) were settled on 2026-12-09.)

**Reads with:** [Companion plan](./constant-time-critical-paths-plan.md) (currently a `stage: DESIGN` seed on trunk; keeping it at `stage: DESIGN` skips task-schema validation, whereas promoting it to `stage: DECIDED` — or omitting `stage` — requires `planning-actions: none` and `depends-on` naming `constant-time-critical-paths.md` in frontmatter plus a `## Tasks` section of `### Task <local_id>: <Title>` entries carrying `- **Criteria:**` with 1 to 8 `- **c<N>:**` bullets and optional `- **After:**`, `- **Seat:**`, and `- **Waits on questions:**` citing blocked questions in backtick-quoted repo-relative form (`docs/design/constant-time-critical-paths.md#<OQ-id>`) for [`OQ-CT2`](#OQ-CT2), [`OQ-CT3`](#OQ-CT3), or [`OQ-CT4`](#OQ-CT4), or `none` where unblocked), [Own-process write bytes and in-memory SQLite temporary storage](./loop-pass-write-volume.md) (prior SQLite temp-file fix), [Read-face timing sampler](./tillr-read-face-timing.md) (live latency monitoring), [Landing principles](./landing-principles.md) (the settled rule that cost must not rise with trunk activity), and [the tillr roadmap](../tillr/roadmap.md).

---

## 1. Terms, invariants, and scope

Three existing terms keep their meanings from [the tillr roadmap](../tillr/roadmap.md) and [the read-face timing design](./tillr-read-face-timing.md#1-terms-rulings-and-non-goals): **drain** (the scheduling loop in [`tools/tillr-drain/`](../../tools/tillr-drain/)), **gate** (the check runner in [`tools/tillr-gate/`](../../tools/tillr-gate/)), and **read face** (a read-only CLI command such as `tillr drain why` or `tillr watch status`). Five terms are defined here:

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
- Implementing code in this design wave (implementation slices live in the [companion plan](./constant-time-critical-paths-plan.md); any commit that promotes that plan to `stage: DECIDED` must carry `planning-actions: none`, `depends-on` naming `constant-time-critical-paths.md`, and `## Tasks` using `### Task <local_id>: <Title>` with `- **Criteria:**` and `- **Waits on questions:**` citing remaining open questions in backtick-quoted repo-relative form (`docs/design/constant-time-critical-paths.md#<OQ-id>`) for [`OQ-CT2`](#OQ-CT2), [`OQ-CT3`](#OQ-CT3), or [`OQ-CT4`](#OQ-CT4), or `none` for unblocked slices).

---

## 2. Complexity Inventory: verified wrong-scaling offenders

Every entry below was verified directly against the repository at commit `c69af0f8`.

### 2.1 Event-log full-history and full-kind folds

The `events` table carries only two secondary indexes (`events_by_object(object_id, seq)` and `events_by_kind(kind, seq)` in [`tools/tillr/event/append.go`](../../tools/tillr/event/append.go)) plus seven narrow partial expression indexes in [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go). There is no `(kind, ts, seq)` index and no `(object_type, seq)` index.

| Critical path | Verified code seam | Scales with today | Must scale with | Concrete mechanism |
| :--- | :--- | :--- | :--- | :--- |
| Pending-work history fold (cold reads and warm loop iteration) | `ReadPendingHistory` / `FoldPendingHistoryWithMeta` in [`pass.go`](../../tools/tillr-drain/internal/planner/pass.go); `PendingHistoryCacheEntry` in [`pending_cache.go`](../../tools/tillr-drain/internal/planner/pending_cache.go) | $O(E_{\text{pending}})$ on cold open (`tillr drain why`, `tillr drain plan`, fresh loop); $O(I)$ in warm loop because `Works` keeps `Done == true` items forever | $O(I_{\text{active}})$ on cold open; $O(\Delta E)$ on warm tick | Materialized `active_item_work` projection table (evicting terminal items) plus active-only in-memory cache |
| Watch time-window queries | `TillrStoreSource.ReadWindow` (`WHERE ts >= ? AND ts <= ? AND kind IN (...)`) in [`tillr_source.go`](../../tools/tillr/watch/tillr_source.go); `math.MinInt64` read in [`eval.go`](../../tools/tillr/watch/eval.go) | $O(E_{\text{kind}})$ because `events_by_kind` is ordered by `(kind, seq)`, not `(kind, ts)` | $O(\Delta E_{\text{window}})$ | Covering `(kind, ts, seq)` index on `events` (or bounded telemetry ring tables per [`OQ-CT2`](#OQ-CT2)) and cursor-bounded `ReadSince` |
| Control Room efficiency window metrics | `WHERE kind IN ('drain.fast-gate-timing', 'drain.lane-cpu', ...) AND ts >= ? AND ts <= ?` in [`control_room_metrics.go`](../../tools/tillr-view/control_room_metrics.go) | $O(E_{\text{kind}})$ across all historical timing and CPU events | $O(1)$ | Incremental materialized rollup table for 24h and 7d efficiency buckets plus `(kind, ts, seq)` index |
| Control Room heavy-proof status and median | `SELECT ... FROM events WHERE kind = 'drain.heavy-progress' ORDER BY seq ASC` in [`control_room.go`](../../tools/tillr-view/control_room.go) | $O(E_{\text{heavy-progress}})$ on every poll | $O(1)$ | Materialized `heavy_proof_summary` row (current in-flight state plus rolling window of last $N$ completed durations) |
| Readiness refusal, retry-ack, and gate-verdict folds | `readRefusals`, `readRetryAcks`, `readRetryAuthorizations`, and verdict scan in [`readiness.go`](../../tools/tillr-drain/readiness/readiness.go) | $O(E_{\text{refusal}} + E_{\text{verdict}} + R_{\text{retries}})$ | $O(I_{\text{active}})$ | Project latest refusal, retry authorization, and verdict onto active-item / latest-run columns |
| Item fault and dirty-boundary fold | `Read` and `ReadForItems` in [`tools/tillr-drain/faults/read.go`](../../tools/tillr-drain/faults/read.go) | $O(E_{\text{fault}} + E_{\text{dirty-boundary}})$ from `seq = 0` | $O(I_{\text{active}})$ | Materialized `active_item_faults` table (inserted on hold, deleted on clear) |
| Observatory run, landing, conflict, call, and usage scans | `running_work.go` (all `drain.started`), `running.go` (all `gate.verdict`), `waiting_conflict.go` (all `item.conflict`), `landings.go` (all `land.landing` / `drain.revert` / `drain.refusal`), `landing_calls.go` (all `object_type = 'call'`, unindexed), `usage.go` (all `run.finish` with `json_extract`) in [`tools/tillr-view/`](../../tools/tillr-view/) | $O(E_{\text{kind}})$ or $O(E)$ full table scan on every page load | $O(I_{\text{active}})$ or $O(\text{page\_size})$ | Materialized active projections, explicit `spend_status` column on `runs`, and keyset-paginated archive queries ([`OQ-CT4`](#OQ-CT4)) |
| Item worker-record lookup | `readWorkerRecordsOfItem` (`run.progress`, `run.children-recorded`, `run.observation-error` filtered by unindexed `json_extract(payload, '$.item_id')`) in [`worker_records.go`](../../tools/tillr-view/worker_records.go) | $O(E_{\text{progress}})$ per Item page load | $O(E_{\text{item\_runs}})$ | Query strictly through `events_by_object` for the item's known `run_id` set (no payload scan across all runs) |
| Event-cache slice copying and `ObjectTypes` scan | `eventCache.readSelected` in [`eventcache.go`](../../tools/tillr/store/eventcache.go) and `readNarrow` in [`narrowcache.go`](../../tools/tillr/store/narrowcache.go) | $O(E_{\text{kind}})$ copy and sort per call; $O(E)$ scan for `ObjectTypes` | $O(\Delta E)$ | Replace whole-history `EventsOfKind` callers with cursor-based `seq > last_seq` incremental consumers and remove `ObjectTypes`-only scans |

### 2.2 Full-table scans of unbounded historical tables

| Critical path | Verified code seam | Scales with today | Must scale with | Concrete mechanism |
| :--- | :--- | :--- | :--- | :--- |
| State-partition reconciliation snapshot | `ReadSnapshot` in [`tools/tillr/statepartition/snapshot.go`](../../tools/tillr/statepartition/snapshot.go) | $O(I + R + R_{\text{ro}} + L + E_{\text{conflict}})$: scans every row of `items`, `runs` (filtering `isLiveRunState` in Go), `read_only_runs`, `landings`, `item_edges`, `item_splits`, and all `item.conflict` events | $O(I_{\text{active}} + K_{\text{live}})$ | Partial indexes on live states (`runs` live, `items` non-terminal, `holds` active, `read_only_runs` unsettled), active-conflict projection, and targeted `landings` lookup for non-terminal items only |
| Landing proof and duplicate-commit check | `SELECT ... FROM landings WHERE trunk_after = ? AND result = ?` in [`proof.go`](../../tools/tillr-land/land/proof.go) and [`landing.go`](../../tools/tillr-land/land/landing.go) | $O(L)$ full table scan: `landings_trunk` is `(trunk_before, trunk_after)`, so `trunk_after` is not the leading column | $O(\log L) \approx O(1)$ | Add index `landings_trunk_after(trunk_after, result)` in [`tools/tillr-land/schema/ddl/ddl.go`](../../tools/tillr-land/schema/ddl/ddl.go) |
| Watch sidecar projections (`items`, `fixer_checks`, `workflow_selections`) | `TillrStoreSource.Project` calling `loadAllItems`, `loadAllFixerChecks`, `loadAllWorkflows` in [`tillr_source.go`](../../tools/tillr/watch/tillr_source.go) and [`watch_reader.go`](../../tools/tillr-item/schema/watch_reader.go) | $O(I)$ full `items` table load on every watch pass | $O(I_{\text{active}})$ | Filter projections to non-terminal items (using `items_state` index) plus point lookups for any recently referenced terminal subject |
| Watch status and silence counts | `GROUP BY state` / `settlement_state` / `triage_state` in [`status.go`](../../tools/tillr/watch/status.go) and correlated `WHERE a.silence_id = s.silence_id` in [`silences.go`](../../tools/tillr/watch/silences.go) | $O(A_{\text{total}})$ full scan of all historical resolved `alert_episodes` | $O(A_{\text{open}})$ or $O(1)$ | Partial indexes on open/unsettled episodes plus `alert_episodes_silence(silence_id)` and materialized episode counters |
| Observatory and item-order full `items` loads | `serveread.go`, `lanes.go`, `split.go`, `disabled_tests.go` in [`tools/tillr-view/`](../../tools/tillr-view/); `order_places.go`, `reconcile.go`, `followups.go`, `sync.go` in [`tools/tillr-item/item/`](../../tools/tillr-item/item/) | $O(I)$ full `items` table scans on every poll or queue reorder | $O(I_{\text{active}})$ or $O(\text{page\_size})$ | Scope live queries to non-terminal states via partial/covering index `(state, rank, item_id)` and paginate closed/landed archives |
| High-churn telemetry bloat in `events` | `drain.process-cpu`, `drain.read-face-timing`, `drain.loop-pass`, `drain.lane-cpu`, `drain.heavy-progress`, legacy `run.child-session` (1.26M+ rows recorded in [`eventcache.go`](../../tools/tillr/store/eventcache.go)) | $O(\text{uptime})$ unbounded WAL and B-tree growth in `events` | $O(1)$ bounded ring | Bounded ring-buffer tables or periodic retention compaction ([`OQ-CT2`](#OQ-CT2)) |

### 2.3 Filesystem and `/proc` walks scaled to historical directories

Live stores accumulate over 2,200 historical item directories under `.tillr/lanes/`. Every full `os.ReadDir(laneRoot)` scales linearly with total historical items ever staged, and nesting `/proc` scans inside that loop makes worktree collection quadratic.

| Critical path | Verified code seam | Scales with today | Must scale with | Concrete mechanism |
| :--- | :--- | :--- | :--- | :--- |
| Idle worktree collection and live-child check | `collectIdleWorktrees` in [`worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go) calling `dirHasLiveChildProcess` in [`ended_item_lane.go`](../../tools/tillr-drain/drain/ended_item_lane.go) -> `LiveRunWorkerPIDs` (`os.ReadDir("/proc")`) in [`workers.go`](../../tools/tillr-drain/internal/procguard/workers.go) | $O(D \cdot P)$ (every historical `.tillr/lanes/` entry and scratch dir triggers a full `/proc` scan!) | $O(D_{\text{active}} + P)$ | Take ONE `/proc` snapshot per sweep, and iterate only indexed active/collectable lane directories ([`OQ-CT3`](#OQ-CT3)) |
| Lane disk-budget measurement | `MeasureLaneRoot` (`os.ReadDir(laneRoot)` + recursive `dirBytes` via `filepath.WalkDir`) in [`budget.go`](../../tools/tillr-drain/internal/worktreebudget/budget.go) | $O(D \cdot F_{\text{worktree}})$ | $O(D_{\text{active}})$ | Measure only active/indexed directories and track cached per-lane byte estimates updated on run settlement |
| Pre/post-run boundary snapshots | `TakePlainSnapshot` (`os.ReadDir(absLaneRoot)` + `statPlainEntry` on all entries, plus recursive idle-lane walks) in [`plain.go`](../../tools/tillr-drain/internal/boundary/plain.go) | $O(D)$ before and after every worker run | $O(D_{\text{active}})$ | Snapshot only the active lane set (or an isolated `active/` directory root per [`OQ-CT3`](#OQ-CT3)) |
| Ended-item lane reclamation and operator brief | `reclaimEndedItemLanes` in [`ended_item_lane.go`](../../tools/tillr-drain/drain/ended_item_lane.go); `operator_brief.go` in [`tools/tillr-cli/operator_brief.go`](../../tools/tillr-cli/operator_brief.go) | $O(D)$ (plus `filepath.WalkDir` per worktree in `operator_brief.go`) | $O(D_{\text{pending\_reclaim}})$ | Query an indexed `lane_dirs` table (or `lanes` active-disk flag) for ended lanes awaiting collection |

### 2.4 Unbounded Git history walks

| Critical path | Verified code seam | Scales with today | Must scale with | Concrete mechanism |
| :--- | :--- | :--- | :--- | :--- |
| Advancing global green watermark | `DeriveGlobalGreen` (`git rev-list --first-parent <trunkRef>`) in [`watermarks.go`](../../tools/tillr-drain/heavyrun/watermarks.go) | $O(C)$ (walks every commit on `main` since repository genesis) | $O(\Delta C)$ (commits since previous `refs/tillr/green`) | Walk `oldGreen..trunkRef` (bounded to commits after the current green ref); fall back to pairwise `git merge-base --is-ancestor` across the ~10 required check commits only when `oldGreen` is unset or non-ancestor |
| Rebased landing detection | `RebasedLanding` (`git rev-list --first-parent <tip>` + full `landings` scan + per-row `git cat-file -e`) in [`heavy_rebase.go`](../../tools/tillr-drain/heavyrun/heavy_rebase.go) | $O(C + L)$ | $O(\Delta C_{\text{rewrite}})$ | Bound the commit walk to `greenCommit..tip` (or `trunk_history.lost_tip` merge base) and query only `landings` whose `event_seq` is within the unproved window |
| Operator brief unproved commit count | `git rev-list --count <tip>` fallback in [`operator_brief.go`](../../tools/tillr-cli/operator_brief.go) | $O(C)$ when green ref is absent | $O(1)$ / bounded | Cap with `--max-count` (for example `1000`) and display `1000+` rather than walking genesis |

---

## 3. Target architecture: five mechanisms for $O(1)$ and $O(\Delta)$ critical paths

### 3.1 Mechanism 1: Incremental materialized projections with one-writer discipline

Every state currently reconstructed by folding `events` from `seq = 0` or scanning terminal rows moves to a small materialized projection table whose row count is bounded by the active set:

- **`active_item_work`**: one row per non-terminal item holding its current pending-work state, latest run ID, lane ID, latest refusal step, latest gate verdict digest, retry authorization, and active conflict run ID. Rows are inserted or updated on item/run/refusal/verdict/conflict writes and deleted when the item enters a terminal state (`landed`, `closed`, `resolved-elsewhere`).
- **`active_item_faults`**: one row per currently held item (replacing full folds of `drain.item-fault`, `drain.item-fault-cleared`, and dirty `boundary.check`). Deleted on clear or terminal item transition.
- **`heavy_proof_summary` and `control_room_rollups`**: single-row or fixed-bucket summary tables (for example, 24 hourly buckets and 7 daily buckets for efficiency metrics, plus a bounded ring of the last 50 heavy-proof durations for `HeavyProofMedianMS`).
- **One-writer rule and rebuild path**: Every projection is updated strictly with its source event or state mutation using custom Go-side projection helpers or a benchmark-selected pluggable embedded library / tiny in-process TSDB engine rather than SQLite JSON triggers (settled by [`OQ-CT1`](#OQ-CT1)). No read face ever mutates a projection. If a schema upgrade or recovery leaves a projection out of sync, `tillr-store rebuild-projections` reconstructs all projections deterministically from the authoritative tables and events in one exclusive write transaction, recording a `projection_head_seq` watermark in `meta`.
- **Degenerate inputs and failure handling**: On an empty store or zero active items, every projection returns an empty set in $O(1)$ without error. If a write transaction rolls back, the projection update rolls back atomically with the event append.

### 3.2 Mechanism 2: Cursor-based $O(\Delta)$ readers and active-set eviction

Long-lived consumers (`tillr-drain loop`, `tillr-watch`, `tillr-view`) must never re-read or re-copy history from `seq = 0`:

- Every incremental consumer persists or tracks `last_seq` and queries `WHERE kind = ? AND seq > ? ORDER BY seq`.
- Warm in-memory caches (`PendingHistoryCacheEntry`) evict items as soon as they reach a terminal state so in-memory maps stay $O(I_{\text{active}})$ rather than $O(I)$.
- Store replacement detection (checking that the event at `last_seq` still matches its cached kind and timestamp) stays intact so a restored database cleanly resets the cursor to `0` and triggers one bounded rebuild.

### 3.3 Mechanism 3: Covering and partial indexes plus bounded telemetry storage

SQLite supports partial indexes (`WHERE ...`) and composite covering indexes that keep active-set lookups tiny even when historical tables hold 100,000+ rows:

- **`landings`**: add `landings_trunk_after(trunk_after, result)` so every `proof.go` and `landing.go` lookup is an index seek.
- **`runs`**: add partial index `runs_live(state, run_id, item_id, lane_id) WHERE state NOT IN ('finished', 'failed', 'interrupted', 'reaped', 'cancelled')` so `statepartition.ReadSnapshot` reads only live runs.
- **`items`**: add partial index `items_active(state, rank, item_id) WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere')` so planners, `statepartition`, `tillr-watch`, and `tillr-view` never touch landed or closed items.
- **`alert_episodes`**: add partial index `alert_episodes_active(state, rule_id, subject_key) WHERE state != 'resolved'`, `alert_episodes_unsettled(settlement_state, state) WHERE settlement_state != 'settled'`, and `alert_episodes_silence(silence_id) WHERE silence_id IS NOT NULL`.
- **`events`**: add `events_kind_ts(kind, ts, seq)` for time-windowed queries (or eliminate time-window scans on `events` entirely by moving high-churn telemetry to bounded ring tables per [`OQ-CT2`](#OQ-CT2)).
- **High-churn telemetry retention**: `drain.process-cpu`, `drain.read-face-timing`, `drain.loop-pass`, `drain.lane-cpu`, `drain.heavy-progress`, and `drain.heartbeat` carry bounded operational value (hours to days, not years). Keeping them in bounded ring-buffer tables (default retention: 7 days or 10,000 rows per kind, configurable in `.tillr.toml`) prevents unbounded WAL growth and keeps `events` small and semantic.

### 3.4 Mechanism 4: Active-set directory indexing and single-pass `/proc` snapshots

- **Active lane directory index**: Track every on-disk lane directory in SQLite (either a `disk_present` / `collectable` column on `lanes` or a small `lane_dirs` table maintained by staging and reclamation). `collectIdleWorktrees`, `reclaimEndedItemLanes`, `MeasureLaneRoot`, and `TakePlainSnapshot` read the active index instead of calling `os.ReadDir(laneRoot)` over 2,200+ historical directories.
- **Directory hygiene**: Either remove ended item directories promptly after terminal settlement and green-ref containment, or separate `.tillr/lanes/active/` from `.tillr/lanes/archive/` ([`OQ-CT3`](#OQ-CT3)).
- **Single-pass `/proc` snapshot**: Capture `LiveRunWorkerPIDs` once at the start of each collection or reap sweep and pass the resulting map into per-directory checks, reducing `collectIdleWorktrees` from $O(D \cdot P)$ to $O(D_{\text{active}} + P)$.

### 3.5 Mechanism 5: Bounded Git history walks

- **`DeriveGlobalGreen`**: Read the current `refs/tillr/green` SHA (`oldGreen`) first. When `oldGreen` is set and is an ancestor of `trunkRef`, run `git rev-list --first-parent oldGreen..trunkRef` so the walk covers only commits since the last green advance ($O(\Delta C)$). Only when `oldGreen` is absent or rewritten fall back to pairwise `git merge-base --is-ancestor` over the required check green commits ($O(K_{\text{checks}})$).
- **`RebasedLanding`**: Bound the first-parent set to `greenCommit..tip` (or `merge-base(lostTip, tip)..tip`), and query `landings` only for rows whose `event_seq` is at or after the oldest unproved landing.
- **`operator_brief.go`**: Pass `--max-count=1000` to `git rev-list --count` whenever no lower bound SHA exists.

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

- Build a deterministic synthetic fixture generator that creates two stores with identical active state (10 active items, 3 live runs, 3 active lane directories, 5 open alerts) but different historical scale:
  - **Small store**: 100 historical landed items, 100 historical runs, 100 historical landings, 100 historical alerts, 500 historical events, 10 historical `.tillr/lanes/` entries.
  - **Large store**: 100,000 historical events (including 50,000 high-churn telemetry rows and 20,000 `drain.started` / `gate.verdict` / `drain.refusal` rows), 5,000 historical landed items, 5,000 historical runs, 5,000 historical landings, 5,000 resolved alerts, and 2,500 historical `.tillr/lanes/` entries.
- Execute each critical path (`passPlans`, `Why`, `statepartition.ReadSnapshot`, `collectIdleWorktrees`, `TillrStoreSource.ReadWindow` + `Project`, `control_room` payload, `land.Proof`) against both stores and assert:
  1. **Bounded row/entry visits**: SQLite row reads (via a read counter or `eventRowsRead`), `os.ReadDir` entry counts, and `/proc` scan counts on the Large store stay within `2x` of the Small store (and strictly $O(1)$ in historical row count).
  2. **Bounded wall-time ratio**: Median wall time on the Large store stays within `2x` of the Small store (with a generous floor such as `5ms` to avoid timer-jitter flakes).
- Per [`OQ-CT5`](#OQ-CT5), the millisecond `EXPLAIN QUERY PLAN` no-full-`SCAN` suite runs in the fast pre-gate and the `100k`-row synthetic scale-invariance suite runs in the heavy gate.

---

## 5. Rollout, risks, and observable done state

### Existing stores on ship day

On first writable open after upgrade, `store.migrate` applies the new indexes and projection tables inside one `IMMEDIATE` transaction and runs a one-time backfill for `active_item_work`, `active_item_faults`, `heavy_proof_summary`, `control_room_rollups`, and `lane_dirs`. Read-only faces (`tillr drain why`, `tillr-view`, `tillr watch status`) remain strictly read-only and never migrate; if opened against an unmigrated store, they either report the schema-version mismatch clearly or fall back until `tillr-drain` or `tillr-store` migrates the store.

### Risks and mitigations

| Risk | Mitigation |
| :--- | :--- |
| Projection drift between `events` and materialized tables | Maintain projections atomically inside the same `store.Tx` as source writes, verify parity in tests, and ship `tillr-store rebuild-projections` as a deterministic repair verb. |
| Added indexes slow down write transactions | Use narrow partial indexes (`WHERE state NOT IN (...)`) so terminal rows are never indexed, keeping index B-trees tiny and write overhead negligible. |
| Scale-invariance wall-time assertions flake on noisy CI hosts | Assert deterministic work counters (SQLite rows scanned, `/proc` scans, `ReadDir` entries) as the hard gate, and use wall-time ratio only with a noise floor or inside the dedicated heavy-gate suite ([`OQ-CT5`](#OQ-CT5)). |

### Observable done state

An operator running a store with 100,000+ historical events, 5,000+ landed items, and 2,500+ historical lane directories observes:

- `tillr drain why`, `tillr drain plan`, `tillr watch status`, and `tillr-view` Control Room respond in tens of milliseconds (confirmed by `drain.read-face-timing` samples).
- `drain.loop-pass` pass duration and own-process write volume stay flat as the store ages.
- Both the `EXPLAIN QUERY PLAN` guard suite and the `100` vs `100,000`-row scale-invariance suite pass in CI.

---

## 6. Open questions

1. 💬 **OQ-CT2: Should high-churn telemetry move out of `events` into bounded ring-buffer tables, or stay in `events` with periodic pruning?**

   <!-- vantage: question id=OQ-CT2 leaning="Move high-churn telemetry (drain.process-cpu, drain.read-face-timing, drain.loop-pass, drain.lane-cpu, drain.heartbeat) into bounded ring-buffer tables with a 7-day or 10,000-row cap per kind, keeping events strictly append-only for domain history." -->

   Option A routes high-churn telemetry (`drain.process-cpu`, `drain.read-face-timing`, `drain.loop-pass`, `drain.lane-cpu`, `drain.heartbeat`) into dedicated bounded ring-buffer tables (default 7 days or 10,000 rows per kind) and updates `tillr-watch` and `tillr-view` to read them, keeping `events` strictly append-only and small. Option B keeps telemetry in `events`, adds a `(kind, ts, seq)` index, and periodically `DELETE`s old telemetry rows, which breaks the strict append-only invariant of `events` and causes SQLite free-page churn.

   _Leaning:_ Move high-churn telemetry (`drain.process-cpu`, `drain.read-face-timing`, `drain.loop-pass`, `drain.lane-cpu`, `drain.heartbeat`) into bounded ring-buffer tables with a 7-day or 10,000-row cap per kind, keeping `events` strictly append-only for domain history.

   **Answer:**
   > _(empty)_

2. 💬 **OQ-CT3: How should `.tillr/lanes/` prevent 2,200+ historical item directories from slowing down active lane sweeps?**

   <!-- vantage: question id=OQ-CT3 leaning="Track active on-disk lane directories in SQLite and remove ended item directories immediately after terminal settlement and green-ref containment, keeping .tillr/lanes/ containing only active or preserved items." -->

   Option A tracks active on-disk directories in an indexed SQLite table and removes ended item directories immediately after terminal settlement and green-ref containment, so `.tillr/lanes/` contains only active or preserved items. Option B keeps ended item directories on disk for post-mortem inspection under a separate `.tillr/lanes/archive/` directory while live sweeps touch only `.tillr/lanes/active/`.

   _Leaning:_ Track active on-disk lane directories in SQLite and remove ended item directories immediately after terminal settlement and green-ref containment, keeping `.tillr/lanes/` containing only active or preserved items.

   **Answer:**
   > _(empty)_

3. 💬 **OQ-CT4: Should `tillr-view` (Observatory) default to active-set plus bounded-window views with cursor pagination for archives, or keep unbounded full-history endpoints?**

   <!-- vantage: question id=OQ-CT4 leaning="Default live Observatory views to active items plus 24h and 7d materialized rollups, and require explicit keyset cursor pagination for historical item, run, and landing archives." -->

   Option A scopes all live Observatory endpoints (`Control Room`, `Queue`, `Running`, `Waiting`) to active items and materialized 24h/7d rollups, and requires keyset cursor pagination (`before_seq` / `limit`) for historical archives of landed items, runs, and landings. Option B keeps unbounded full-history endpoints and tries to cache them in memory inside `tillr-view`, which still incurs $O(I + E)$ startup cost and unbounded RAM growth.

   _Leaning:_ Default live Observatory views to active items plus 24h and 7d materialized rollups, and require explicit keyset cursor pagination for historical item, run, and landing archives.

   **Answer:**
   > _(empty)_

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-CT1"></a>[OQ-CT1](#OQ-CT1) | **Owner ruling:** Build custom Go-side projections or adopt a fast pluggable embedded library / tiny in-process TSDB engine rather than relying on SQLite JSON triggers, choosing the fastest option by engineering benchmark: *"we should absolutely code our own if that's going to be a major speedup or look for libraries. tons of people do stuff like this. or maybe we can use a tiny server ins ide. another pluggable piece I'm sure exists. tons of tsdbs these days."* | 2026-12-09 | [Section 3](#3-target-architecture-five-mechanisms-for-o1-and-odelta-critical-paths) | No |
| <a id="OQ-CT5"></a>[OQ-CT5](#OQ-CT5) | **Owner ruling:** Run the millisecond `EXPLAIN QUERY PLAN` no-full-`SCAN` suite in the fast pre-gate and run the `100k`-row synthetic scale-invariance suite in the heavy gate: *"heavy"* | 2026-12-09 | [Section 4](#4-principle-zero-mechanical-regression-guards) | No |
