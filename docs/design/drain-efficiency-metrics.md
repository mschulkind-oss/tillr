---
title: "Post-hoc drain efficiency metrics: dynamic time-range and bucketed projections for tillr-view CLI and priceless Observatory"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-23
tags: [design, observatory, tillr-view, efficiency, metrics, cli]
summary: "Read-only post-hoc drain efficiency metrics computed dynamically from raw runs and events over arbitrary windows (--window or --since/--until) and optional time buckets (--bucket 1h|6h|1d). Shares one index-backed Go projection across tillr-view efficiency (full recorded USD spend plus tokens) and Observatory GET /api/v1/efficiency + Pulse Drain Efficiency card (strictly priceless under standing owner ruling OQ-OR1)."
next: "Build Tasks ef1b, ef2, and ef3 in drain-efficiency-metrics-plan.md (initial Task ef1 engine and CLI landed in 5bb36b5e, db849d6f, and fe388935)."
depends-on:
  - ../reference/observatory-redesign.md#why-its-this-way
  - ../reference/observatory-design.md#why-its-this-way
  - ./observatory-control-room.md
  - ./constant-time-critical-paths.md
  - ./agy-usage-extract-unknown-cost.md
vantage:
  status-chip: true
---

# Post-hoc drain efficiency metrics: dynamic time-range and bucketed projections for `tillr-view` CLI and priceless Observatory

**Status:** 2026-12-23. Zero open questions; initial Task `ef1` engine and CLI landed on `main` (`5bb36b5e`, `db849d6f`, `fe388935`), while the time-varying capacity-hours timeline (`ef1b`), priceless Observatory API (`ef2`), and Pulse card (`ef3`) remain owed. Ground truth re-verified against `HEAD` (`91d68de7`). All eight design decisions ([`D-EF1`](#D-EF1)–[`D-EF8`](#D-EF8)) are designer's decisions synthesized from the filed operator request, which the owner may overturn.

> **In short.** Operators need post-hoc drain efficiency readouts — landing rate, lane utilization and median landed `build` duration, retry multiplier, goodput and overhead per landing, and top non-landed `seat:end_cause` leaks — computed dynamically from raw `runs` and `events` over any rolling window, explicit RFC 3339 range, or time-bucketed series without mutating the store. One shared, index-backed Go engine in `tools/tillr-view` serves both the `tillr-view efficiency` CLI (with full recorded USD spend and token metrics) and Observatory's `GET /api/v1/efficiency` API plus compact Pulse card (strictly priceless on tokens and run-hours under standing owner ruling [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way)).

**Why it matters.** Today `tools/tillr-view/control_room_metrics.go` (`projectControlRoomEfficiencySQL`) exposes only five fixed `24h`/`7d` gate/contention numbers on `GET /api/v1/control-room`, with no CLI face, no arbitrary time ranges or bucketing, no lane utilization or median landed `build` duration, no retry multiplier, and no `seat:end_cause` non-landed leak breakdown.

**The shape.** A pure range/bucket planner plus one read-only SQLite projection (`tools/tillr-view/efficiency.go`) backed by existing indexes and one additive `runs_finished_at` index in `RunDDL`, exposed through `tillr-view efficiency` (CLI, full recorded USD + tokens) and `GET /api/v1/efficiency` plus a compact **Drain Efficiency** card on Pulse (Observatory, priceless allowlist projection).

**Cost.** One additive index (`runs_finished_at ON runs (finished_at, started_at)`) in `RunDDL` with zero `SchemaVersion` bump and a read-only `runs_started_at` fallback on unmigrated stores, zero new SQLite tables, zero `tillr-view` writes, zero new npm dependencies, and zero changes to existing `GET /api/v1/control-room` fields or `Speed & Efficiency` card contracts.

**Start at [§2](#2-time-ranges-bucketing-and-index-backed-read-model-d-ef1-d-ef2)** and **[§3](#3-exact-metric-definitions-and-provenance-d-ef3-d-ef4-d-ef5)** — the rest falls out of them.

**Needs your ruling:** None — all eight decisions ([`D-EF1`](#D-EF1)–[`D-EF8`](#D-EF8)) are designer's decisions (synthesized from the filed operator request) that the owner may overturn; Observatory's priceless boundary is already settled by standing owner ruling [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way).

**Reads with:** [`drain-efficiency-metrics-plan.md`](./drain-efficiency-metrics-plan.md) (companion build plan with tasks `ef1` [landed], `ef1b`, `ef2`, and `ef3`), [Observatory redesign](../reference/observatory-redesign.md) ([`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way) priceless rule and `D-OR4` six-mark provenance), [Observatory Control Room](./observatory-control-room.md) (Pulse layout and existing `Speed & Efficiency` card), [Constant-time critical paths](./constant-time-critical-paths.md) (no-full-`SCAN` query discipline), and [AGY unknown-cost accounting](./agy-usage-extract-unknown-cost.md) (`NULL` cost provenance).

**Conflict disposition (2026-12-23):** The `OBSTACLE: trunk` (`checks: statemap`) conflict recorded against base `19e65760` reported unrelated drift between [`tools/tillr-roll/roll/roll-lifecycle.sm`](../../tools/tillr-roll/roll/roll-lifecycle.sm) (and its mirror in [`yolo-packs/tillr/files/local/share/tillr/tillr-roll/roll/roll-lifecycle.sm`](../../yolo-packs/tillr/files/local/share/tillr/tillr-roll/roll/roll-lifecycle.sm)) and [`docs/reference/roll-lifecycle-transitions.md`](../reference/roll-lifecycle-transitions.md), which required no design change for `roll-lifecycle`. That drift is already resolved on `main` by `4d6734c6` (`docs(statemap): regenerate roll lifecycle transitions from roll-lifecycle.sm`), and `go run -C tools/statemap ./cmd/statemap-repo-check --liveness` exited `0` on `91d68de7` (2026-12-23), so the historical `19e65760` failure no longer holds. With `statemap` green, this amendment carries forward the time-varying capacity-hours, split `telemetry.db` snapshot, and null-utilization settlement (`D-EF2`, `D-EF3`, `D-EF5`) that the earlier `19e65760` run was blocked from landing, reconciles the landed initial `ef1` implementation (`5bb36b5e`, `db849d6f`, `fe388935`), and schedules the capacity-timeline upgrade as Task `ef1b` in [`drain-efficiency-metrics-plan.md`](./drain-efficiency-metrics-plan.md).

---

## 1. Ground truth on `91d68de7` and governing boundaries

Direct inspection of `tools/tillr-view/`, `tools/tillr/event/`, `tools/tillr/telemetry/`, `tools/tillr-run/`, `tools/tillr-land/`, and `tools/tillr-drain/` at `91d68de7` establishes five facts this design builds on rather than working around:

1. **Exact SQLite columns and indexes.**
   - `runs` (`RunDDL` in [`tools/tillr-run/schema/ddl/ddl.go`](../../tools/tillr-run/schema/ddl/ddl.go)) stores `run_id`, `item_id` (nullable), `lane_id`, `backend`, `seat` (nullable), `state`, `end_cause` (nullable), `started_at` (Unix ms, `NOT NULL` from schema v1), `finished_at` (Unix ms, `NOT NULL` from schema v1; `0` while running, never `NULL`), `usage_tokens` (nullable; already rolls up parent + child totals per `RollChildren` in [`tools/tillr-run/run/child_usage.go`](../../tools/tillr-run/run/child_usage.go)), `usage_cost_usd` (nullable; `NULL` means unreported, never `$0`), and `event_seq`. Indexes in `RunDDL` and [`tools/tillr-run/schema/schema.go`](../../tools/tillr-run/schema/schema.go): `runs_started_at(started_at)`, `runs_lane_started(lane_id, started_at)`, `runs_finished_at(finished_at, started_at)` (added under [`D-EF2`](#D-EF2) in `5bb36b5e`, idempotent `CREATE INDEX IF NOT EXISTS` with no `SchemaVersion` bump), and partial `runs_live(state, run_id, item_id, lane_id) WHERE state IN ('staged', 'running', 'stopping')`, alongside `runs_item_started(item_id, started_at)` on drain stores. There is no `runs.attempt` column; [`tools/tillr-view/efficiency_read.go`](../../tools/tillr-view/efficiency_read.go) probes `runs_finished_at` and keeps a read-only `runs_started_at` fallback for unmigrated legacy stores so every overlapping run is retrieved without silent drops or full-table scans.
   - `events` (`EventsDDL` in [`tools/tillr/event/append.go`](../../tools/tillr/event/append.go)) stores `seq`, `ts` (Unix ms), `kind`, `object_type`, `object_id`, `revision`, and JSON `payload`. Existing indexes include `idx_events_kind_ts(kind, ts DESC)` and `idx_events_object_kind_seq(object_id, kind, seq DESC)`.
   - `land.landing` events (`appendLanding` in [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go)) set `object_type = 'item'`, `object_id = Landing.ItemID`, `ts = at.UnixMilli()`, and JSON payload fields `item_id`, `run_id`, `result` (`landed`, `squash-conflict`, or `refused`), and `kind` (`final` or `early`). Only `result = 'landed'` moved trunk.
   - The current configured ordinary lane target lives in `drain_runtime_config` (`RuntimeConfigSchema` in [`tools/tillr-drain/schema/ddl/ddl.go`](../../tools/tillr-drain/schema/ddl/ddl.go)) under `key = 'ordinary_lanes'` (`value_json` integer, `updated_at` RFC 3339). Mutations that record the prior value append `drain.config-changed` events (`ChangedKind` in [`tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go), `object_type = 'drain-config'`, `object_id = 'ordinary_lanes'`, payload fields `key`, `previous`, `value`). Historical pass capacity snapshots live in `drain.capacity` samples (`Summary.LaneCap` as `lane_cap` in [`tools/tillr-drain/internal/capacity/capacity.go`](../../tools/tillr-drain/internal/capacity/capacity.go)) inside adjacent `telemetry.db` (`telemetry.ReadTelemetryWindow` in [`tools/tillr/telemetry/read.go`](../../tools/tillr/telemetry/read.go)), with fallback to legacy `events WHERE kind = 'drain.capacity'`, as `projectControlRoomCapacitySQL` in [`tools/tillr-view/control_room.go`](../../tools/tillr-view/control_room.go) already reads. Raw telemetry is compacted after 24 hours by default, so `telemetry.db` alone cannot prove an arbitrary older capacity timeline. The initial `ef1` landing (`5bb36b5e`, `db849d6f`, `fe388935`) implemented the earlier single-constant capacity lookup inside `state.db` (`readCapacity` in [`tools/tillr-view/efficiency_read.go`](../../tools/tillr-view/efficiency_read.go)); Task `ef1b` upgrades it to the time-varying capacity timeline below.
2. **Existing Control Room efficiency vs. this feature.** `projectControlRoomEfficiencySQL` in [`tools/tillr-view/control_room_metrics.go`](../../tools/tillr-view/control_room_metrics.go) serves fixed `24h` and `7d` rows on `GET /api/v1/control-room` for the existing Pulse **Speed & Efficiency** link card (`Gate CPU med`, `Over-budget`, `Goodput`, `Wheel-spin`, `Contention`). Leaving that contract untouched preserves every existing Control Room API and Vitest invariant while the new engine delivers the requested post-hoc metrics, CLI face, arbitrary ranges, and time bucketing.
3. **Existing `tillr-audit window` separation.** Task `pea2` of [`periodic-run-efficiency-and-bug-cluster-audits-plan.md`](./periodic-run-efficiency-and-bug-cluster-audits-plan.md) computes run-count-bounded (`100..200` terminal runs) scout audit packets inside `tillr-audit`. This design computes time-bounded (`--window` or `--since`/`--until`, optional `--bucket`) operator readouts inside `tillr-view`. The two surfaces are complementary and share no mutable state.
4. **Standing owner ruling on Observatory prices ([`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way)).** Standing owner ruling [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way) (2026-11-15) states verbatim: *"Show tokens by kind, model, backend and latency; show no dollar price anywhere."* On Observatory HTTP, `writeJSON` in [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) enforces this through `withoutPrices` in [`tools/tillr-view/priceless.go`](../../tools/tillr-view/priceless.go) (which strips keys containing `cost` and redacts currency amounts and named USD strings), and `TestUsageRoutesNeverExposePrices` in [`tools/tillr-view/usage_internal_test.go`](../../tools/tillr-view/usage_internal_test.go) asserts this across every `GET` registration in `serve.go`. By contrast, `tillr-view`'s terminal CLI faces (`running --json`, `statusline --json`, `trace`) already emit recorded `cost_usd` directly, and `priceless.go` explicitly scopes price removal to the HTTP face. Applying [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way) directly (following the same precedent as [`OQ-BE1`](./observatory-benchmark-explorer.md#7-decision-ledger)): `tillr-view efficiency` CLI reports full recorded USD spend alongside token metrics, while `GET /api/v1/efficiency` and the Observatory UI card remain strictly priceless, leaving any Observatory dollar display in [`Prices on the observatory`](../roadmap.md#icebox).
5. **No silent fallbacks on missing usage or capacity (`D-OR4`).** Backends such as `agy` report tokens with `usage_cost_usd IS NULL` ([`agy-usage-extract-unknown-cost.md`](./agy-usage-extract-unknown-cost.md)), and `command` backends record `spend_status = 'not-applicable'`. Missing measurements stay `null` with explicit `unreported_runs` and `lower_bound` flags rather than synthesizing `0` or `$0.00`.

---

## 2. Time ranges, bucketing, and index-backed read model (`D-EF1`, `D-EF2`)

### 2.1 Pure range and bucket planner (`D-EF1`)

Keep all input validation, window resolution, and bucket grid construction in one pure, clock-injected Go function (`resolveEfficiencyWindow(req efficiencyWindowInput, now time.Time) (efficiencyWindow, error)`) shared identically by the CLI and HTTP handlers:

- **Default range:** When none of `window`, `since`, or `until` is given, default to a rolling `24h` window anchored to `now`: `[now - 24h, now)`.
- **Rolling duration (`window`):** Accepts positive Go durations (`time.ParseDuration`, e.g., `30m`, `1h`, `6h`, `24h`) **plus** day-unit durations (`d` = `24h`, e.g., `1d`, `7d`, `30d`, `2d12h`) via a small explicit parser so `7d` and `30d` work without relying on `time.ParseDuration` (which rejects `d`). Zero, negative, or malformed durations are rejected.
- **Explicit bounds (`since` / `until`):** RFC 3339 timestamps (normalized to UTC Unix milliseconds).
  - Mutually exclusive with `window`; combining `window` with either `since` or `until` is rejected.
  - `since` without `until` defaults `until` to `now`.
  - `until` without `since` is rejected (prevents unbounded historical scans).
  - Bounds are half-open `[from_ms, to_ms)` and must satisfy `from_ms < to_ms` strictly.
- **Clock anchor:** CLI defaults `now` to `time.Now().UTC()` and accepts `--now <RFC3339>` for deterministic tests (matching `status`, `waiting`, `alarms`, `running`, and `statusline`). HTTP always anchors `now` to the response's `serverSnapshot.GeneratedAt` (never the browser clock, per [Observatory redesign](../reference/observatory-redesign.md#principles-and-invariants)).
- **Optional time bucketing (`bucket`):** Closed set of `""` (no bucketing — summary only), `"1h"` (`3_600_000` ms), `"6h"` (`21_600_000` ms), or `"1d"` (`86_400_000` ms). Any other non-empty value is rejected.
  - **UTC alignment with edge clamping:** Buckets align to UTC epoch multiples of `bucket_ms` (`floor(from_ms / bucket_ms) * bucket_ms`, advancing by `bucket_ms` while `b_start < to_ms`). The first bucket's effective start clamps to `from_ms` and the last bucket's effective end clamps to `to_ms`. Each bucket records its exact `from`, `to`, `wall_hours`, and `partial_bucket: true` whenever `effective_end - effective_start < bucket_ms`. The sum of bucket `wall_hours` always equals the window's exact `wall_hours`.
  - **Cardinality ceiling:** At most **`720` buckets** per request (covering `30d` at `1h`, `180d` at `6h`, and nearly two years at `1d`). A request that would produce `> 720` buckets is refused with exit code `2` (CLI) or HTTP `400` (API), naming the `720`-bucket cap and advising a coarser bucket size.
- **Leak limit (`top`):** Positive integer count of non-landed leak rows, default `5`, valid range `1..50`. Values outside `1..50` are rejected.

### 2.2 Read-only, index-backed SQLite queries (`D-EF2`)

All `state.db` queries run inside a single `store.OpenRead` + `ReadTx` snapshot, so run/event metrics, buckets, and the response cursor observe one consistent state point. Capacity samples from adjacent `telemetry.db` are read in one separate read-only transaction (`telemetry.ReadTelemetryWindow` / `telemetry.OpenReadOnly`), because SQLite cannot join these two independently checkpointed databases into one atomic snapshot; the report names that split provenance. No query writes to SQLite, creates sidecar files, or performs a full table scan (`SCAN`) on `runs` or `events`.

To retrieve **all** runs overlapping `[from_ms, to_ms)` without any fixed lookback cutoff (so a completed run that started 25 hours — or arbitrarily long — before `from_ms` and finished inside `[from_ms, to_ms)`, or spanned the entire window past `to_ms`, is never silently dropped), add one additive composite index to `RunDDL` in [`tools/tillr-run/schema/ddl/ddl.go`](../../tools/tillr-run/schema/ddl/ddl.go):

```sql
CREATE INDEX IF NOT EXISTS runs_finished_at ON runs (finished_at, started_at);
```

Because `finished_at` and `started_at` are original `NOT NULL` columns of `runs` and `migrate()` executes `RunDDL` idempotently on every migrating write-open, no `SchemaVersion` bump is required. Inside the read-only `ReadTx`, `tillr-view` probes `SELECT 1 FROM sqlite_master WHERE type = 'index' AND name = 'runs_finished_at'` once to select the optimal straddling-run query while remaining 100% compatible with unmigrated legacy stores opened read-only:

| Step | Query predicate | Index used | Scaling |
| :--- | :--- | :--- | :--- |
| 1. Window landings | `events WHERE kind = 'land.landing' AND ts >= ? AND ts < ? ORDER BY ts ASC, seq ASC` | `idx_events_kind_ts` | `O(landings_in_window)` |
| 2a. Window-started runs | `runs WHERE started_at >= ? AND started_at < ? ORDER BY started_at ASC, run_id ASC` | `runs_started_at` | `O(runs_in_window)` |
| 2b. Completed straddling runs (all overlaps, no lookback cutoff) | When `runs_finished_at` exists: `runs WHERE finished_at > 0 AND finished_at > ? AND +started_at < ?` (params `from_ms, from_ms`; unary `+` disqualifies `runs_started_at` so SQLite searches `runs_finished_at` and filters `started_at < from_ms` inside the composite index before table lookup). Legacy fallback when `runs_finished_at` is absent: `runs WHERE finished_at > 0 AND finished_at > ? AND started_at < ?` (params `from_ms, from_ms`). | `runs_finished_at` (migrated/fresh); `runs_started_at` (legacy read-only fallback) | `O(runs_finishing_after_from)` (`O(runs_in_window)` on rolling windows); zero `SCAN` on either path |
| 3. Live runs | `runs WHERE state IN ('staged', 'running', 'stopping')` (deduplicated by `run_id` into steps 2a–2b; only rows with `started_at < to_ms` overlap the window) | `runs_live` | `O(active_runs)` |
| 4. Landed-item `build` runs | Only when `len(landed_item_ids) > 0`: chunked (≤ 500 IDs/chunk) `runs WHERE item_id IN (...) AND seat = 'build' ORDER BY item_id, started_at, run_id` | `runs_item_started` | `O(build_runs_for_landed_items)` |
| 5. Prior landing watermarks | Only when `len(landed_item_ids) > 0`: chunked `events WHERE object_id IN (...) AND kind = 'land.landing' AND ts < ? ORDER BY object_id, seq DESC` to bound recurring items to their latest landing cycle | `idx_events_object_kind_seq` | `O(prior_landings_for_landed_items)` |
| 6. Capacity timeline | One current `drain_runtime_config` row for `ordinary_lanes`, `drain.config-changed` events (`object_type = 'drain-config'`, `object_id = 'ordinary_lanes'`), and `drain.capacity` samples (adjacent `telemetry.db` raw window plus the latest sample at or before `from_ms`; legacy `state.db` `events WHERE kind = 'drain.capacity'` are the fallback). Merge them into half-open capacity intervals; an interval without an observed lane count stays `unrecorded` rather than borrowing a current target. | `drain_runtime_config` primary key / `idx_events_kind_ts` / `idx_events_object_kind_seq` / `telemetry_samples_kind_subject_ts` (or Tier-2 `idx_telemetry_samples_kind_subject_ts`) | `O(capacity_changes_in_window + log history)` |
| 7. Not-applicable spend | `markNotApplicable` in [`tools/tillr-view/efficiency_read.go`](../../tools/tillr-view/efficiency_read.go) on runs from step 2a (`started_at ∈ [from_ms, to_ms)`) whose `usage_cost_usd IS NULL` or `usage_tokens IS NULL`, so `command` backend runs (`run.finish` with `spend_status = 'not-applicable'`) are excluded from `unreported_runs`; cost and token missingness are classified separately | `idx_events_object_kind_seq` | `O(null_usage_runs_in_window)` |

**Completeness proof for overlapping runs:** Every run overlapping `[from_ms, to_ms)` satisfies `started_at < to_ms` and falls into at least one of three sets:

- `started_at >= from_ms`, returned by step 2a;
- `started_at < from_ms` and still active (`state IN ('staged', 'running', 'stopping')`), returned by step 3;
- `started_at < from_ms` and completed with `finished_at > from_ms`, returned by step 2b regardless of how long before `from_ms` it started (1 minute, 25 hours, or 30 days) and regardless of whether `finished_at` fell inside `[from_ms, to_ms)` or after `to_ms`.

Deduplicating by `run_id` across steps 2a, 2b, and 3 yields the exact complete overlap set.

Legacy stores missing optional columns (`seat`, `end_cause`, `usage_tokens`, `usage_cost_usd`) reuse `queryRuns` in [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go), which falls back to `NULL` projections without failing.

**One-writer and concurrency:** `tillr-view` writes no table (`tillr-view` contract in [`tillr-utility-contracts/tillr-view.md`](./tillr-utility-contracts/tillr-view.md)). Concurrent HTTP requests read independent WAL snapshots and share cached computations through `sharedAnswers` in [`tools/tillr-view/shared.go`](../../tools/tillr-view/shared.go) keyed by `(event_head_seq, from_ms_bucketed_or_explicit, to_ms, bucket, top, capacity_fingerprint)` when `from`/`to` are explicit (rolling `window` queries anchor to `snapshot.generated_at` and key on `(event_head_seq, generated_at_sec, window, bucket, top, capacity_fingerprint)` so rapid bursts coalesce without going stale).

---

## 3. Exact metric definitions and provenance (`D-EF3`, `D-EF4`, `D-EF5`)

Let `wall_hours = float64(to_ms - from_ms) / 3_600_000.0` (strictly `> 0`). Every rate/ratio divides by `0` nowhere: whenever a denominator is `0` or `unrecorded`, the derived metric is JSON `null` (rendered as `—` or `n/a` in text/UI with explicit sample size and provenance).

### 3.1 Landing rate (`D-EF3`)

From step 1 (`kind = 'land.landing'` in `[from_ms, to_ms)`), identify each event's item ID as `COALESCE(NULLIF(object_id, ''), json_extract(payload, '$.item_id'))` and result as `json_extract(payload, '$.result')`:

- `distinct_landed_items`: count of distinct non-empty item IDs with `result = 'landed'`.
- `landed_events`: count of `land.landing` events with `result = 'landed'`.
- `total_landing_events`: count of all `land.landing` events regardless of `result` (includes `squash-conflict` and `refused` attempts so landing contention is visible beside trunk-advancing landings).
- `distinct_landed_items_per_hour = float64(distinct_landed_items) / wall_hours`.
- `landed_events_per_hour = float64(landed_events) / wall_hours`.
- `total_landing_events_per_hour = float64(total_landing_events) / wall_hours`.

Let `landed_item_ids` be the set of distinct non-empty item IDs with `result = 'landed'` in `[from_ms, to_ms)`.

### 3.2 Lane utilization and median landed `build` duration (`D-EF3`)

- **Capacity-hours (a time-varying denominator):** Lane capacity is not assumed constant over an arbitrary post-hoc window. Build a half-open capacity timeline for `[from_ms, to_ms)` from the latest recorded `lane_cap` at or before `from_ms` plus every valid `drain.capacity` / `drain.config-changed` change inside the window. `drain_runtime_config` may establish a baseline only when its RFC 3339 `updated_at <= from_ms`; reconstruct prior config-change values from `drain.config-changed` (`previous`) when the window ends before that row's effective time. Adjacent raw `telemetry.db` samples are preferred, legacy `state.db` `events WHERE kind = 'drain.capacity'` are the fallback, and the fresh-loop default (`2`) is never guessed.
  - For every interval with a recorded `lane_cap >= 0`, contribute `interval_hours * lane_cap` to `available_lane_hours`. Report `capacity_coverage_hours` (sum of intervals whose capacity is known), `capacity_unrecorded_hours`, `capacity_changed_in_window`, and the effective `capacity_source` (`"telemetry_capacity"`, `"config_events"`, `"mixed"`, or `"unrecorded"`). Report `configured_lane_capacity` as the latest recorded value at or before `to_ms` for display only; it is not used as a single-window denominator.
  - `lane_utilization = total_run_hours / available_lane_hours` only when the exact capacity intervals cover the full `[from_ms, to_ms)` range and `available_lane_hours > 0`. If any capacity interval is unknown, `available_lane_hours == 0`, or coverage is incomplete, set `lane_utilization = null` and `partial = true`. Internally the coverage test uses milliseconds, while JSON/text fields expose hours. A recorded zero-capacity interval still counts as coverage (and contributes zero); it is not treated as missing.
  - Because raw `drain.capacity` samples are compacted after 24 hours by default, a `7d`/`30d` request may legitimately have `capacity_unrecorded_hours > 0` and a null utilization. Older gaps may be filled only from authoritative `drain.config-changed` events or legacy `state.db` `drain.capacity` events; `telemetry_rollups.max_payload_sample` is not a capacity timeline and is never substituted. This truthfulness rule takes precedence over returning a plausible percentage.
- **Total run-hours (interval-overlap clamped across all overlapping runs):**
  - Across the deduplicated union of step 2a (window-started runs), step 2b (all completed straddling runs with `started_at < from_ms` and `finished_at > from_ms`), and step 3 (live runs with `started_at < to_ms`), determine each run's effective end:
    - Terminal run with `finished_at > 0 && finished_at >= started_at`: `end_ms = finished_at`.
    - Active run (`state IN ('staged', 'running', 'stopping')`) with `finished_at == 0`: `end_ms = min(now_ms, to_ms)` (marking `in_flight_runs++` and `partial = true` whenever the active run's clamped overlap is `> 0`).
    - Terminal run started inside `[from_ms, to_ms)` (step 2a) with `finished_at == 0 || finished_at < started_at`: skip duration and increment `unrecorded_duration_runs`.
  - Add `max(0, min(end_ms, to_ms) - max(started_at, from_ms))` to `total_run_ms`.
  - `total_run_hours = float64(total_run_ms) / 3_600_000.0`.
  - `lane_utilization` uses the time-varying `available_lane_hours` denominator defined above. Because express lanes run outside the ordinary lane cap ([`AGENTS.md`](../../AGENTS.md#operating-the-loop-here)), it may legitimately exceed `1.0` (`> 100%`) and is **not** clamped.
- **Median single `build` duration for landed items:**
  - For each `item_id ∈ landed_item_ids`, determine its **landing cycle** *(coined here)*: `(prev_landed_ts, last_landed_ts_in_window]`, where `last_landed_ts_in_window` is the latest `result = 'landed'` timestamp for that item in `[from_ms, to_ms)` and `prev_landed_ts` is the latest `result = 'landed'` timestamp for that item strictly before `from_ms` (from step 5, or `0` if none).
  - From step 4 (`seat = 'build'`), collect every completed (`finished_at > 0 && finished_at >= started_at`) `build` run for that item with `started_at > prev_landed_ts && started_at <= last_landed_ts_in_window`.
  - Sort durations (`finished_at - started_at`, in ms) ascending; compute exact median (`v[n/2]` for odd `n`, `(v[n/2-1]+v[n/2])/2` for even `n`). Report `median_landed_build_duration_ms` (`null` when `n == 0`) and `landed_build_duration_samples = n`.
  - *Resume caveat (documented, not hidden):* Because `runs` upserts reuse the same `run_id` row on resume and overwrite `started_at` to the resumed segment (`tools/tillr-run/run/exec.go`), a resumed `build` run contributes its latest recorded segment duration rather than summing historical `run.resume` segments.

### 3.3 Retry multiplier (`D-EF3`)

Using the exact same per-landed-item landing-cycle `build` run set (including non-completed or failed `build` runs in `(prev_landed_ts, last_landed_ts_in_window]`), compute the requested average `build` attempts per landed item across **all** `distinct_landed_items`:

- `landed_build_attempts`: total count of `build`-seat runs across `landed_item_ids` in their landing cycle.
- `retry_multiplier = float64(landed_build_attempts) / float64(distinct_landed_items)` (`null` only when `distinct_landed_items == 0`).
- Companion provenance fields (exposed alongside `retry_multiplier` without altering its denominator):
  - `landed_items_with_build`: count of distinct items in `landed_item_ids` with `>= 1` `build`-seat run in their landing cycle.
  - `landed_items_without_build = distinct_landed_items - landed_items_with_build`: count of landed items with `0` recorded `build`-seat runs (such as `design`-only or `docs`-only landings, or legacy `seat IS NULL` rows).
- Because the denominator is all `distinct_landed_items`, `retry_multiplier` matches the request literally: e.g., two landed items where one took two `build` attempts and the other was a `design`-only landing with zero `build` runs yields `retry_multiplier = 2 / 2 = 1.0` (`1.00×`), and a window whose landed items all had zero `build` runs yields `0.0` (`0.00×`).

### 3.4 Spend goodput, all-in cost per landing, and token equivalents (`D-EF4`)

Attributed run set: all runs from step 2a (`started_at >= from_ms && started_at < to_ms`). Restricting both numerator (`item_id ∈ landed_item_ids`) and denominator (all runs in `[from_ms, to_ms)`) to this single window set guarantees two mathematical invariants: `0.0 <= goodput_ratio <= 1.0` and `overhead_multiplier >= 1.0` whenever defined.

- **USD spend block (`spend`, CLI only — omitted on Observatory HTTP/UI per `D-EF6`):**
  - Sum `usage_cost_usd` over runs with `usage_cost_usd IS NOT NULL` into `total_cost_usd` and (for `item_id ∈ landed_item_ids`) into `landed_item_cost_usd`; `non_landed_cost_usd = total_cost_usd - landed_item_cost_usd`.
  - Count `reported_runs` (`usage_cost_usd IS NOT NULL`), `not_applicable_runs` (`usage_cost_usd IS NULL` and marked `not-applicable` by step 7), and `unreported_runs` (remaining `usage_cost_usd IS NULL`, including `agy` and in-flight runs). Set `lower_bound = (unreported_runs > 0)`.
  - If `reported_runs == 0`, set `total_cost_usd`, `landed_item_cost_usd`, `non_landed_cost_usd`, `goodput_ratio`, `all_in_cost_usd_per_landing`, and `overhead_multiplier` to `null`.
  - Otherwise:
    - `goodput_ratio = landed_item_cost_usd / total_cost_usd` (`null` if `total_cost_usd == 0`).
    - `all_in_cost_usd_per_landing = total_cost_usd / float64(distinct_landed_items)` (`null` if `distinct_landed_items == 0`).
    - `overhead_multiplier = total_cost_usd / landed_item_cost_usd` (`null` if `landed_item_cost_usd == 0`).
- **Token block (`tokens`, emitted on BOTH CLI and Observatory HTTP/UI):**
  - Identical semantics over `usage_tokens`: `total_tokens`, `landed_item_tokens`, `non_landed_tokens`, `goodput_ratio`, `tokens_per_landing`, `overhead_multiplier`, `reported_runs`, `unreported_runs`, `not_applicable_runs`, and `lower_bound`.

### 3.5 Top non-landed spend/token leaks (`D-EF4`)

Across runs from step 2a (`started_at >= from_ms && started_at < to_ms`) whose `item_id` is **not** in `landed_item_ids` (including runs with empty/`NULL` `item_id`):

- Normalize `seat`: trimmed `runs.seat`, or `"unknown-seat"` when empty/`NULL`.
- Normalize `end_cause`: trimmed `runs.end_cause`, or `"in-flight"` when empty/`NULL` and `state IN ('staged', 'running', 'stopping')`, else `"unrecorded"`.
- Group by `bucket = seat + ":" + end_cause`.
- Track per bucket: `cost_usd` (sum of known costs; `null` if zero runs in bucket reported cost), `share_of_total_cost`, `tokens` (sum of known tokens; `null` if zero reported), `share_of_total_tokens`, `run_hours` (clamped overlap in `[from_ms, to_ms)`), `run_count`, `distinct_items` (non-empty `item_id`s), `cost_unreported_runs`, `token_unreported_runs`, and `lower_bound`.
- **Ranking and truncation:**
  - **CLI (`tillr-view efficiency`):** Sort descending by `cost_usd` (treating `null` as `-1`), tie-breaking by `tokens` desc, `run_hours` desc, `run_count` desc, `bucket` asc. Keep top `top` rows and report `total_leak_buckets` (count before truncation).
  - **Observatory HTTP/UI (`GET /api/v1/efficiency`):** Priceless allowlist projection drops all `cost`/`usd` fields and sorts descending by `tokens` (treating `null` as `-1`), tie-breaking by `run_hours` desc, `run_count` desc, `bucket` asc.

### 3.6 Per-bucket attribution rules (`D-EF5`)

When `bucket` (`1h`, `6h`, or `1d`) is specified, `buckets[]` contains one entry per UTC-aligned clamped slice `[b_start, b_end)` in chronological order:

- **Interval-split run-hours and capacity-hours:** Every overlapping run from the deduplicated union of steps 2a, 2b, and 3 contributes `max(0, min(end_ms, b_end) - max(started_at, b_start))` to that bucket's `total_run_hours`; intersect the same bucket with the capacity timeline to compute bucket-local `available_lane_hours`. `lane_utilization` is null for that bucket when capacity coverage is incomplete or all recorded capacity in that bucket is zero.
- **Bucket-local landings & retries:** `landing_rate`, `median_landed_build_duration_ms`, and `retry_multiplier` use the items that landed inside `[b_start, b_end)` (with `retry_multiplier = bucket_landed_build_attempts / bucket_distinct_landed_items`, `null` only when `bucket_distinct_landed_items == 0`).
- **Window-consistent goodput:** Bucket `spend` (CLI) and `tokens` (CLI + Observatory) attribute each step 2a run to the bucket containing its `started_at` and classify `landed_item_*` against the **whole-window `landed_item_ids`**. This prevents cross-bucket builds (e.g., build runs in hour `10:00`, lands at `11:02`) from falsely reading as `0%` goodput in hour `10:00`, and guarantees that bucket `total_*`, `landed_item_*`, and `non_landed_*` sums add up exactly to the top-level window summary.
- **Leak table stays summary-level:** `top_non_landed_leaks` is computed once on the report summary rather than duplicated inside each of up to 720 bucket objects.

---

## 4. CLI surface (`tillr-view efficiency`) (`D-EF6`)

Add an `efficiency` face to `run(args []string)` in [`tools/tillr-view/main.go`](../../tools/tillr-view/main.go) and register its schema in [`tools/tillr-view/discovery.go`](../../tools/tillr-view/discovery.go):

```text
tillr-view efficiency --store <db> [--window 24h] [--since <RFC3339>] [--until <RFC3339>] [--bucket 1h|6h|1d] [--top 5] [--now <RFC3339>] [--json]
```

- **Flags:** Standard Go `flag.FlagSet` via `newFlagSet("efficiency")` and `parseFlags` (rejecting extra positional args). `--store` is required.
- **Exit codes:** Follow `tillr-view` conventions (`tools/tillr-view/main.go` and `tools/tillr-view/source.go`):
  - `0`: success or `-h`/`--help`.
  - `2`: invocation error (missing `--store`, mutually exclusive `--window` + `--since`/`--until`, `--until` without `--since`, `since >= until`, invalid duration/RFC 3339/bucket/top, `> 720` buckets, nonexistent store path).
  - `3`: unreadable store or unsupported schema version (`exitFor`).
- **JSON output (`--json`):** Standard `envelope("view.efficiency", payload)` (`record.Envelope` with `record_version`, `kind: "view.efficiency"`, `producer.utility: "view"`, `created_at`, `payload` containing `snapshot`, `window`, `summary`, `top_non_landed_leaks`, `total_leak_buckets`, and optional `buckets[]` omitted when `--bucket` is unset). Includes full `spend` (USD) and `tokens` blocks.
- **Text output (default):** Compact tabular-aligned terminal report printing:
  1. Window bounds (`from` → `to`, `wall_hours`, configured lane capacity + source, partial/lower-bound markers if any).
  2. Summary metrics block (Landing rate, Lane utilization & median landed `build` duration, Retry multiplier, Spend goodput / all-in `$/landing` / overhead multiplier, Token goodput / tokens per landing / token overhead).
  3. Top non-landed leaks table (`seat:end_cause`, `$`, `% spend`, `tokens`, `run-hrs`, `runs`, `items`).
  4. Optional bucket table when `--bucket` is set (`Bucket`, `Landed`, `Items/hr`, `Util%`, `Retry`, `Goodput%`, `$/land`, `Tokens`).

---

## 5. Observatory API and compact Pulse Efficiency card (`D-EF7`, `D-EF8`)

### 5.1 Priceless HTTP endpoint `GET /api/v1/efficiency` (`D-EF7`)

Register `GET /api/v1/efficiency` in `(*server).routes()` ([`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go)) returning standard `apiResponse{Snapshot, Data}`:

- **Query parameters:** `window` (default `24h` when `since`/`until` omitted), `since` (RFC 3339), `until` (RFC 3339), `bucket` (`""` | `1h` | `6h` | `1d`), `top` (`1..50`, default `5`). Any invalid or conflicting parameter, duplicate parameter, or `> 720`-bucket request returns HTTP `400` (`apiFailure` with `error.code: "invalid-query"`). Unreadable/absent store returns HTTP `503` via existing `apierror.go` mapping.
- **Priceless allowlist projection ([`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way)):**
  - Build the HTTP response using dedicated priceless Go structs (`httpEfficiencyReport`, `httpEfficiencySummary`, `httpEfficiencyTokens`, `httpEfficiencyLeak`, `httpEfficiencyBucket`) that copy **zero** `cost` or `usd` fields from `efficiencyReport`.
  - Pass the response through `writeJSON` / `withoutPrices` as defense-in-depth, and sanitize leak `seat`/`end_cause` strings if any unexpected currency glyph appears (matching `benchmarks_clean.go` discipline so no `$€£¥` character can ever reach the wire).
  - `TestUsageRoutesNeverExposePrices` in [`tools/tillr-view/usage_internal_test.go`](../../tools/tillr-view/usage_internal_test.go) plus a dedicated `GET /api/v1/efficiency` priceless test (with populated `usage_cost_usd` rows) assert HTTP `200`, zero `cost`/`usd` keys, and zero `$€£¥` characters in raw and decoded bodies.

### 5.2 Compact Drain Efficiency card on Observatory Pulse (`D-EF8`)

Add a compact **Drain Efficiency** card (`<article className="pulse-card pulse-card--outcomes" aria-label="Drain Efficiency">`) in the Outcomes Row of [`tools/tillr-view/web/src/components/Home.tsx`](../../tools/tillr-view/web/src/components/Home.tsx), alongside the existing **Speed & Efficiency** link card (leaving **Speed & Efficiency** and every existing `Home` test assertion untouched):

- **Data hook & live refresh:** `useEfficiencyQuery(live, paused, params)` in [`tools/tillr-view/web/src/models/queries.ts`](../../tools/tillr-view/web/src/models/queries.ts) fetching `GET /api/v1/efficiency`, invalidated on `control-room`, `landings`, and `snapshot` WebSocket frames (`socket.ts`), falling back to 5s polling when disconnected, and freezing cleanly whenever Observatory **Pause** is active (`D-OCR6`).
- **Compact controls:**
  - **Window preset buttons:** `1h`, `6h`, `24h` (default), `7d`, `30d` (`aria-pressed`), plus a compact `Custom` toggle revealing inline RFC 3339 `Since` / `Until` inputs with validation feedback and an `Apply` action so arbitrary ranges work directly from the card without cluttering the default single-viewport Pulse layout (`D-OCR9`).
  - **Bucket selector:** `Off` (default), `1h`, `6h`, `1d`. When a bucket is active, render a compact Recharts bar/line visualization (`ResponsiveContainer` + `ComposedChart` / `BarChart` using the existing `recharts` dependency in `tools/tillr-view/web/package.json` — zero new npm packages per `D-OBS9`) showing per-bucket landing rate and token goodput / utilization, with tabular tooltips.
- **Metrics displayed (all priceless, tabular numerals, `~` partial/lower-bound indicator per `D-OCR4`):**
  1. **Landing rate:** `X.XX items/hr` (`Y.YY events/hr`, `N landed`).
  2. **Lane utilization:** `XX.X%` (`run-hrs / available lane-hrs`) + `Median build: Xm Ys`; incomplete capacity coverage renders `—` with `capacity_unrecorded_hours`, not a percentage.
  3. **Retry multiplier:** `X.XX×` (`build attempts / landed item`).
  4. **Token goodput & overhead:** `XX.X%` goodput, `Nk tok/land`, `X.XX×` overhead (with `~` indicator and tooltip when `lower_bound` or `unreported_runs > 0`).
  5. **Top non-landed leaks:** Compact inline list/mini-table of top `seat:end_cause` buckets showing token share, tokens, run-hours, and run count — zero dollar symbols anywhere.
- **Degenerate states:** Empty store or quiet window renders explicit *"No runs or landings in this range"* copy (never `NaN`, `Infinity`, or blank cards); API errors show a muted inline failure state with retry; missing capacity shows `—` with partial indicator and hover explanation.

---

## 6. Completeness: failure modes, invariants, and what done looks like

- **Empty or fresh store:** Returns exit `0` / HTTP `200` with `distinct_landed_items: 0`, `total_run_hours: 0`, `top_non_landed_leaks: []`, and `null` for all zero-denominator ratios (`retry_multiplier`, `median_landed_build_duration_ms`, `goodput_ratio`, `*_per_landing`, `overhead_multiplier`).
- **Store missing newer tables/columns/indexes:** Missing `runs_finished_at` falls back cleanly onto `runs_started_at` inside the read-only transaction with identical overlap completeness; missing capacity evidence for any sub-range yields `capacity_unrecorded_hours > 0` and null utilization, even when a different current value is recorded; missing `runs` optional columns (`seat`, `end_cause`, `usage_tokens`, `usage_cost_usd`) project as `NULL` and report explicit `unrecorded` / `unknown-seat` / `lower_bound` provenance.
- **Unreadable store / incompatible schema:** CLI exits `3`; HTTP returns `503` with standard `apiFailure` envelope.
- **Malformed or oversized query:** Invalid duration, bad RFC 3339, `window` combined with `since`/`until`, `until` without `since`, `since >= until`, unsupported `bucket`, `top` outside `1..50`, or `> 720` buckets exits `2` (CLI) / returns HTTP `400` (API) without querying SQLite.
- **Forbidden behaviors:** Never open SQLite read-write in `tillr-view`; never apply a fixed lookback cutoff that silently drops completed runs straddling `from_ms`; never perform full-table `SCAN` on `runs` or `events` (enforced by an `EXPLAIN QUERY PLAN` test on both migrated and legacy-fallback paths); never count `result != 'landed'` events as successful landings; never exclude non-build landed items from the `retry_multiplier` denominator; never coerce `NULL` cost/tokens to `0`; never emit any `cost`/`usd` key or `$€£¥` symbol on `GET /api/v1/efficiency` or the React UI; never commit ignored `tools/tillr-view/web/dist/` (commit only `just pack-sync` tracked mirrors).
- **What done looks like:**
  1. Running `tillr-view efficiency --store <db> --window 7d --bucket 1d --json` and `--since ... --until ... --bucket 1h` returns valid `view.efficiency` envelopes with all five metric families, complete overlap duration accounting (including >24h completed straddling runs), UTC-aligned clamped buckets, accurate USD + token provenance, and zero SQLite writes.
  2. `GET /api/v1/efficiency?window=24h&bucket=6h` and `?since=...&until=...` return HTTP `200` priceless payloads matching the CLI's non-price numbers identically on the same store snapshot, while `TestUsageRoutesNeverExposePrices` and `EXPLAIN QUERY PLAN` index tests stay green.
  3. Opening Observatory Pulse (`/`) displays the compact **Drain Efficiency** card with `1h`/`6h`/`24h`/`7d`/`30d` presets, custom RFC 3339 `since`/`until` controls, optional `1h`/`6h`/`1d` bucket chart, and truthful `~` provenance while honoring Pause and keeping zero dollar symbols on screen.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-EF1"></a>[`D-EF1`](#D-EF1) | **Designer's decision (synthesized from the filed operator request; the owner may overturn this).** Support rolling `--window <duration>` (Go durations plus `d` day suffix, default `24h`), mutually exclusive RFC 3339 `--since`/`--until` (`since` alone defaults `until` to `now`; `until` alone refused; `since < until`), optional `--bucket 1h\|6h\|1d` aligned to UTC epoch multiples with edge clamping and a hard `720`-bucket cap, and `--top 1..50` (default `5`), anchored to `time.Now().UTC()`/`--now` in CLI and `snapshot.generated_at` in HTTP. Rejected: using `time.ParseDuration` alone (rejects `7d`/`30d`), allowing unbounded bucket counts (OOM risk), or letting the browser clock anchor HTTP ranges. | 2026-12-22 | [§2.1](#21-pure-range-and-bucket-planner-d-ef1) | Yes (`5bb36b5e`) |
| <a id="D-EF2"></a>[`D-EF2`](#D-EF2) | **Designer's decision (synthesized from the filed operator request; refined 2026-12-23; the owner may overturn this).** Compute efficiency dynamically over all overlapping runs with zero fixed lookback cutoff, using one read-only `ReadTx` for `state.db` and a separately named read-only `telemetry.db` snapshot for capacity evidence: add one additive index `runs_finished_at ON runs (finished_at, started_at)` in `RunDDL` (`tools/tillr-run/schema/ddl/ddl.go`, no `SchemaVersion` bump) and query completed straddling runs with `WHERE finished_at > 0 AND finished_at > ? AND +started_at < ?` when `runs_finished_at` exists (falling back read-only to `WHERE finished_at > 0 AND finished_at > ? AND started_at < ?` on `runs_started_at` for unmigrated stores), alongside `idx_events_kind_ts`, `runs_started_at`, `runs_live`, `runs_item_started`, `idx_events_object_kind_seq`, and `drain_runtime_config`, enforced by an `EXPLAIN QUERY PLAN` no-full-`SCAN` test with zero `tillr-view` writes. Rejected: a bounded lookback cutoff (e.g., 24h) that silently drops completed runs starting earlier than the cutoff and finishing inside the window, adding a materialized rollup table written by `tillr-view`, or full-scanning `runs`. | 2026-12-22, refined 2026-12-23 | [§2.2](#22-read-only-index-backed-sqlite-queries-d-ef2) | Partial (`5bb36b5e`; `telemetry.db` capacity snapshot owed in `ef1b`) |
| <a id="D-EF3"></a>[`D-EF3`](#D-EF3) | **Designer's decision (synthesized from the filed operator request; refined 2026-12-23; the owner may overturn this).** Filter successful landings strictly to `land.landing` with `result = 'landed'` (reporting `distinct_landed_items_per_hour`, `landed_events_per_hour`, and `total_landing_events_per_hour` separately); compute a time-varying `available_lane_hours` capacity timeline from authoritative samples and config-change evidence, never from a guessed/default current cap, and return null utilization for incomplete coverage or zero capacity; compute `total_run_hours` by clamping all overlapping run intervals to `[from_ms, to_ms)` without capping utilization at `100%`; compute `median_landed_build_duration_ms` over completed landing-cycle `build`-seat runs and `retry_multiplier = landed_build_attempts / distinct_landed_items` across all distinct landed items (`null` only when `distinct_landed_items == 0`, exposing `landed_items_with_build` and `landed_items_without_build` as companion provenance counts). Rejected: applying the current lane target to an older window, silently defaulting missing capacity to `2`, treating pruned telemetry rollups as a capacity-change log, counting `squash-conflict`/`refused` as landings, or dividing `landed_build_attempts` only by `landed_items_with_build`. | 2026-12-22, refined 2026-12-23 | [§3.1](#31-landing-rate-d-ef3), [§3.2](#32-lane-utilization-and-median-landed-build-duration-d-ef3), [§3.3](#33-retry-multiplier-d-ef3) | Partial (`db849d6f`; time-varying `available_lane_hours` capacity timeline owed in `ef1b`) |
| <a id="D-EF4"></a>[`D-EF4`](#D-EF4) | **Designer's decision (synthesized from the filed operator request; the owner may overturn this).** Attribute window spend/tokens strictly to runs with `started_at` in `[from_ms, to_ms)` so `0 <= goodput <= 1` and `overhead_multiplier >= 1.0` always hold; keep `NULL` cost/tokens distinct from `0` with `reported_runs`, `unreported_runs`, `not_applicable_runs`, and `lower_bound` flags; normalize missing leak keys to `unknown-seat`, `in-flight`, or `unrecorded` and rank non-landed `seat:end_cause` leaks by recorded `cost_usd` on CLI and by `tokens` on priceless Observatory. Rejected: pulling pre-window runs into `landed_item_spend` (can yield `>100%` goodput), coalescing `NULL` cost to `$0`, or emitting empty `:cause` keys. | 2026-12-22 | [§3.4](#34-spend-goodput-all-in-cost-per-landing-and-token-equivalents-d-ef4), [§3.5](#35-top-non-landed-spendtoken-leaks-d-ef4) | Yes (`db849d6f`) |
| <a id="D-EF5"></a>[`D-EF5`](#D-EF5) | **Designer's decision (synthesized from the filed operator request; refined 2026-12-23; the owner may overturn this).** In bucketed mode (`--bucket 1h\|6h\|1d`), interval-split all overlapping run durations and intersect the capacity timeline across buckets for `total_run_hours`, `available_lane_hours`, and `lane_utilization`, scope bucket landing rate, retry multiplier (divided by all distinct items landing in that bucket), and median landed `build` duration to items landing in that bucket, classify bucket goodput against the whole-window `landed_item_ids` so bucket totals sum exactly to the summary without penalizing cross-bucket builds, and keep `top_non_landed_leaks` at the summary level. Rejected: bucket-local goodput (marks hour-10 builds landing at 11:02 as 0% goodput), applying one constant capacity cap to every bucket, or duplicating leak tables inside up to 720 buckets. | 2026-12-22, refined 2026-12-23 | [§3.6](#36-per-bucket-attribution-rules-d-ef5) | Partial (`fe388935`; bucket-local `available_lane_hours` owed in `ef1b`) |
| <a id="D-EF6"></a>[`D-EF6`](#D-EF6) | **Designer's decision (synthesized from the filed operator request; the owner may overturn this).** Expose `tillr-view efficiency` with default human-readable text output, `--json` returning standard `record.Envelope` (`kind: "view.efficiency"`), full recorded USD spend plus token metrics, `discovery.go` schema registration, and standard `0`/`2`/`3` exit codes. Rejected: omitting USD metrics from CLI (CLI faces such as `running`, `statusline`, and `trace` already report recorded `cost_usd`, and `priceless.go` scopes redaction to HTTP) or inventing a custom JSON envelope. | 2026-12-22 | [§4](#4-cli-surface-tillr-view-efficiency-d-ef6) | Partial (`fe388935`; capacity coverage output owed in `ef1b`) |
| <a id="D-EF7"></a>[`D-EF7`](#D-EF7) | **Designer's decision applying standing owner ruling [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way) (2026-11-15: *"Show tokens by kind, model, backend and latency; show no dollar price anywhere."*), which the owner may overturn.** Expose `GET /api/v1/efficiency` via an explicit priceless allowlist projection over the shared Go engine (token goodput, tokens/landing, token overhead, token-ranked non-landed leaks, zero `cost`/`usd` keys, zero `$€£¥` characters), backed by `withoutPrices` and `TestUsageRoutesNeverExposePrices`; leave any Observatory dollar display in [`Prices on the observatory`](../roadmap.md#icebox). Rejected: carving `/api/v1/efficiency` out of `withoutPrices` without an owner ruling overturning [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way), or bloating `GET /api/v1/control-room` with dynamic range/bucket query parameters. | 2026-12-22 | [§5.1](#51-priceless-http-endpoint-get-apiv1efficiency-d-ef7) | No |
| <a id="D-EF8"></a>[`D-EF8`](#D-EF8) | **Designer's decision (synthesized from the filed operator request; the owner may overturn this).** Render a dedicated compact **Drain Efficiency** card in the Outcomes Row of `Home.tsx` powered by `useEfficiencyQuery` (honoring Pause and WebSocket invalidation), with `1h`/`6h`/`24h`/`7d`/`30d` presets, collapsible RFC 3339 `since`/`until` inputs, optional `1h`/`6h`/`1d` bucket chart via existing `recharts`, and zero changes to the existing **Speed & Efficiency** link card. Rejected: replacing the **Speed & Efficiency** card in place (breaks existing Control Room Pulse contracts and tests) or adding a new frontend charting dependency. | 2026-12-22 | [§5.2](#52-compact-drain-efficiency-card-on-observatory-pulse-d-ef8) | No |
