---
title: "Post-hoc drain efficiency metrics - Companion Build Plan"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
planning-actions: none
tags: [design, plan, observatory, tillr-view, efficiency, metrics, cli]
depends-on:
  - drain-efficiency-metrics.md
summary: "Three-task companion build plan for drain-efficiency-metrics.md: Task ef1 (additive runs_finished_at index in RunDDL + shared index-backed Go efficiency engine + tillr-view efficiency CLI with arbitrary ranges and bucketing), Task ef2 (priceless GET /api/v1/efficiency Observatory API under OQ-OR1), and Task ef3 (compact Pulse Drain Efficiency card, local web/dist rebuild, and pack mirror sync)."
vantage:
  status-chip: true
---

# Post-hoc drain efficiency metrics - Companion Build Plan

**Design:** [`drain-efficiency-metrics.md`](./drain-efficiency-metrics.md). The design wins on all behavior; this plan makes no design decision.

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut, item identifier, seat, dependency edge, verification command, and acceptance criterion in this plan is a designer's decision translating [`D-EF1`](./drain-efficiency-metrics.md#D-EF1) through [`D-EF8`](./drain-efficiency-metrics.md#D-EF8), which are designer's decisions synthesized from the filed operator request. Observatory's priceless HTTP and UI boundary applies standing owner ruling [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way) (2026-11-15: *"Show tokens by kind, model, backend and latency; show no dollar price anywhere."*).

## Tasks

### Task ef1: Build the read-only efficiency aggregation engine and `tillr-view efficiency` CLI

Add the additive `runs_finished_at` index (`CREATE INDEX IF NOT EXISTS runs_finished_at ON runs (finished_at, started_at);`, no `SchemaVersion` bump) to `RunDDL` in [`tools/tillr-run/schema/ddl/ddl.go`](../../tools/tillr-run/schema/ddl/ddl.go), and implement the pure range/bucket planner (`resolveEfficiencyWindow`), the single-`ReadTx` index-backed SQLite efficiency engine (`computeEfficiency`), and the `tillr-view efficiency` CLI face in [`tools/tillr-view/`](../../tools/tillr-view/), reusing existing `queryRuns`, `readSpendNotApplicableFor`, `telemetry.ReadTelemetryWindow`, and `envelope` helpers without altering existing Control Room metrics or writing to SQLite from `tillr-view`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test ./schema/... && go -C tools/tillr-view test . -run 'Efficiency' && just pack-sync && just pack-sync-test`
- **Criteria:**
  - **c1:** `resolveEfficiencyWindow` parses rolling durations via `window` (supporting Go durations plus `d` day suffixes such as `1h`, `6h`, `24h`, `7d`, `30d`, `2d12h`, defaulting to `24h`), mutually exclusive RFC 3339 `since`/`until` (`since` alone defaults `until` to `now`; `until` alone is rejected; `since >= until` is rejected), optional `bucket` in `{1h, 6h, 1d}` aligned to UTC epoch multiples with edge clamping and a hard `720`-bucket cap, and `top` in `1..50` (default `5`), anchored to `now` (`--now` override in CLI) ([`D-EF1`](./drain-efficiency-metrics.md#D-EF1)).
  - **c2:** `RunDDL` in [`tools/tillr-run/schema/ddl/ddl.go`](../../tools/tillr-run/schema/ddl/ddl.go) declares `CREATE INDEX IF NOT EXISTS runs_finished_at ON runs (finished_at, started_at);` with no `SchemaVersion` bump, and `computeEfficiency` runs strictly read-only inside one `ReadTx` to retrieve **all** runs overlapping `[from_ms, to_ms)` with zero fixed lookback cutoff (window-started runs via `runs_started_at`, all completed straddling runs with `started_at < from_ms AND finished_at > from_ms` via `runs_finished_at` using `WHERE finished_at > 0 AND finished_at > ? AND +started_at < ?` with a read-only `runs_started_at` fallback when `runs_finished_at` is absent on unmigrated stores, plus live runs via `runs_live`) and compute all five metric families dynamically from raw `runs`, `events`, and capacity sources: landing rate (`distinct_landed_items_per_hour`, `landed_events_per_hour`, `total_landing_events_per_hour` filtering successful landings strictly to `land.landing` with `result = 'landed'`), lane utilization (`total_run_hours` interval-clamped across all overlapping runs divided by `wall_hours * configured_lane_capacity`, resolving capacity from `drain_runtime_config` then `drain.capacity` then explicit `unrecorded` without guessing `2`, without capping above `1.0`), median single `build` duration for landed items and `retry_multiplier = landed_build_attempts / distinct_landed_items` across all distinct landed items (`null` only when `distinct_landed_items == 0`, exposing `landed_items_with_build` and `landed_items_without_build` as companion fields), window-attributed USD `spend` and `tokens` goodput / per-landing / overhead multiplier preserving `NULL` vs `0` and `not-applicable` provenance (`lower_bound`, `unreported_runs`), and top `seat:end_cause` non-landed leaks normalized for missing `seat`/`end_cause` ([`D-EF2`](./drain-efficiency-metrics.md#D-EF2), [`D-EF3`](./drain-efficiency-metrics.md#D-EF3), [`D-EF4`](./drain-efficiency-metrics.md#D-EF4)).
  - **c3:** When `bucket` (`1h`, `6h`, `1d`) is supplied, `buckets[]` reports chronological UTC-aligned clamped slices with interval-split `total_run_hours`/`lane_utilization` across all overlapping runs (including pre-window completed straddlers), bucket-local landing rate / retry multiplier (divided by all distinct items landed in that bucket) / median landed `build` duration, and window-consistent goodput whose `total_*`, `landed_item_*`, and `non_landed_*` sums equal the top-level summary ([`D-EF5`](./drain-efficiency-metrics.md#D-EF5)).
  - **c4:** `tillr-view efficiency` is dispatched in [`tools/tillr-view/main.go`](../../tools/tillr-view/main.go) and registered in [`tools/tillr-view/discovery.go`](../../tools/tillr-view/discovery.go), prints compact human-readable text tables by default and a standard `record.Envelope` (`kind: "view.efficiency"`) with `--json`, and returns exit `0` on success/`--help`, `2` on invalid flags/ranges/`> 720` buckets/missing store path, and `3` on unreadable or incompatible store ([`D-EF6`](./drain-efficiency-metrics.md#D-EF6)).
  - **c5:** Unit tests verify SQL/metric aggregation and CLI behavior across empty stores, `squash-conflict`/`refused` landings, in-flight runs, **regression fixtures for completed straddling runs that cross any 24h cutoff** (a completed run starting `25h` before `from_ms` and finishing `1h` inside `[from_ms, to_ms)`, plus a completed run starting before `from_ms` and finishing after `to_ms`, verified on both a migrated store with `runs_finished_at` and an unmigrated legacy store without `runs_finished_at`, and in bucketed mode), **regression fixtures for the `retry_multiplier` denominator** (two distinct landed items where one item has two `build` attempts and the other is a `design`-only landing with zero `build` runs asserting `retry_multiplier == 1.0`, `landed_build_attempts == 2`, `landed_items_with_build == 1`, `landed_items_without_build == 1`, plus a window whose landed items all have zero `build` runs asserting `retry_multiplier == 0.0`), recurring items, `agy`/NULL unreported cost vs `$0` vs `not-applicable`, zero/unrecorded capacity, missing legacy `runs` columns, UTC-aligned clamped buckets, `> 720` bucket rejection, and exit codes.
  - **c6:** An `EXPLAIN QUERY PLAN` test asserts that every efficiency SQL query uses its target index (`idx_events_kind_ts`, `runs_started_at`, `runs_finished_at`, `runs_live`, `runs_item_started`, `idx_events_object_kind_seq`) with zero full-table `SCAN` on `runs` or `events`, and also verifies that the legacy-store fallback (without `runs_finished_at`) uses `runs_started_at` with zero full-table `SCAN` on `runs` ([`D-EF2`](./drain-efficiency-metrics.md#D-EF2)).
  - **c7:** `just pack-sync` keeps `yolo-packs/tillr` in sync and `just pack-sync-test` passes.

### Task ef2: Serve the priceless read-only `GET /api/v1/efficiency` Observatory API

Register `GET /api/v1/efficiency` in [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) backed by the shared `computeEfficiency` engine, anchored to `serverSnapshot.GeneratedAt`, cached through `sharedAnswers`, and projected through an explicit priceless allowlist honoring [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ef1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'Efficiency|NeverExposePrices' && just pack-sync && just pack-sync-test`
- **Criteria:**
  - **c1:** `GET /api/v1/efficiency` is registered in `(*server).routes()` in [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go), executes read-only inside one `ReadTx` anchored to `snapshot.generated_at`, returns standard `apiResponse{Snapshot, Data}`, and uses `sharedAnswers` caching without breaking existing `/api/v1/control-room` responses ([`D-EF2`](./drain-efficiency-metrics.md#D-EF2), [`D-EF7`](./drain-efficiency-metrics.md#D-EF7)).
  - **c2:** Query parameter parsing accepts `window`, `since`, `until`, `bucket` (`1h|6h|1d`), and `top` (`1..50`) with identical validation semantics to the CLI, returning HTTP `400` (`apiFailure`, `error.code: "invalid-query"`) on malformed, duplicate, conflicting, or `> 720`-bucket requests and HTTP `503` on an unreadable store ([`D-EF1`](./drain-efficiency-metrics.md#D-EF1), [`D-EF7`](./drain-efficiency-metrics.md#D-EF7)).
  - **c3:** The HTTP response is built from dedicated priceless allowlist types (`httpEfficiencyReport`, `httpEfficiencySummary`, `httpEfficiencyTokens`, `httpEfficiencyLeak`, `httpEfficiencyBucket`) that omit every `cost`/`usd` field, rank `top_non_landed_leaks` by `tokens` (tie-breaking by `run_hours`, `run_count`, `bucket`), pass through `writeJSON` / `withoutPrices`, and ensure no `$€£¥` character can survive even in recorded `seat` or `end_cause` strings ([`D-EF7`](./drain-efficiency-metrics.md#D-EF7)).
  - **c4:** Go HTTP tests cover `200` responses for rolling presets (`1h`, `6h`, `24h`, `7d`, `30d`), explicit `since`/`until`, and `bucket=1h|6h|1d` verifying parity with CLI non-price metrics on the same snapshot, `400` on invalid/conflicting/`> 720`-bucket queries, `503` on unreadable stores, and strict priceless checks over populated `usage_cost_usd` rows while `TestUsageRoutesNeverExposePrices` in [`tools/tillr-view/usage_internal_test.go`](../../tools/tillr-view/usage_internal_test.go) passes green.
  - **c5:** `just pack-sync` keeps `yolo-packs/tillr` in sync and `just pack-sync-test` passes.

### Task ef3: Render the compact Drain Efficiency card on Observatory Pulse and rebuild the embedded bundle

Wire typed API/query hooks and WebSocket invalidation in [`tools/tillr-view/web/src/models/`](../../tools/tillr-view/web/src/models/) and render a compact priceless **Drain Efficiency** card in the Outcomes Row of [`tools/tillr-view/web/src/components/Home.tsx`](../../tools/tillr-view/web/src/components/Home.tsx) without modifying the existing **Speed & Efficiency** link card or adding npm dependencies.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ef2
- **Waits on questions:** none
- **Verify:** `npm --prefix tools/tillr-view/web run typecheck && npm --prefix tools/tillr-view/web test && npm --prefix tools/tillr-view/web run build && go -C tools/tillr-view build -tags observatory . && just pack-sync && just pack-sync-test`
- **Criteria:**
  - **c1:** Typed payload definitions in `web/src/models/types.ts`, fetcher in `web/src/models/api.ts`, and `useEfficiencyQuery(live, paused, params)` in `web/src/models/queries.ts` query `GET /api/v1/efficiency`, invalidate via WebSocket frames in `web/src/models/socket.ts`, fall back to 5s polling when disconnected, and freeze both invalidations and polling when Observatory **Pause** is active ([`D-EF8`](./drain-efficiency-metrics.md#D-EF8)).
  - **c2:** [`tools/tillr-view/web/src/components/Home.tsx`](../../tools/tillr-view/web/src/components/Home.tsx) renders a compact `<article className="pulse-card pulse-card--outcomes" aria-label="Drain Efficiency">` card in the Outcomes Row while leaving the existing `<a href="/performance">Speed & Efficiency</a>` card and its tests unchanged ([`D-EF8`](./drain-efficiency-metrics.md#D-EF8)).
  - **c3:** The card exposes quick window presets (`1h`, `6h`, `24h` default, `7d`, `30d`), a compact custom RFC 3339 `since`/`until` range control with client-side validation feedback, and an optional bucket selector (`Off`, `1h`, `6h`, `1d`) that renders a compact Recharts chart using the existing `recharts` dependency (zero new npm packages).
  - **c4:** The card displays landing rate (distinct items/hr and events/hr), lane utilization + median landed `build` duration, retry multiplier (`build attempts / landed item`), token goodput + tokens/landing + token overhead multiplier with `~` partial/lower-bound provenance indicators, and top non-landed `seat:end_cause` leaks by tokens and run-hours — with explicit empty/error states and zero dollar symbols anywhere.
  - **c5:** Vitest component tests cover `24h`/`7d` switching, arbitrary presets, custom RFC 3339 `since`/`until` submission, `1h`/`6h`/`1d` bucket chart rendering, Pause freezing, empty/partial states, and priceless output; `npm --prefix tools/tillr-view/web run build` and `go -C tools/tillr-view build -tags observatory .` succeed; the commit includes only what `just pack-sync` writes into tracked `yolo-packs/tillr` mirrors (never force-adding ignored `tools/tillr-view/web/dist/`); and `just pack-sync-test` passes.

## Standing repository traps for the builder

- **Go `time.ParseDuration` does not accept `d`:** Parse day suffixes (`7d`, `30d`, `2d12h`) explicitly rather than passing raw `--window` strings straight to `time.ParseDuration`.
- **Retrieving all overlapping completed runs without full-table `SCAN` or silent lookback drops:** Never substitute a fixed lookback window (such as `from_ms - 24h`), which silently drops completed runs that started earlier and finished inside `[from_ms, to_ms)`. Add `CREATE INDEX IF NOT EXISTS runs_finished_at ON runs (finished_at, started_at);` to `RunDDL`, probe `sqlite_master` inside the `ReadTx`, and run `WHERE finished_at > 0 AND finished_at > ? AND +started_at < ?` when `runs_finished_at` exists (the unary `+` keeps SQLite from preferring the narrower `runs_started_at` index) with a read-only fallback to `WHERE finished_at > 0 AND finished_at > ? AND started_at < ?` on unmigrated legacy stores. Never omit `finished_at > 0` or use `INDEXED BY` (which errors on unmigrated stores).
- **`retry_multiplier` denominator is all `distinct_landed_items`:** Divide `landed_build_attempts` by `distinct_landed_items` (never by `landed_items_with_build`) so the metric matches *"average `build` attempts per landed item"* literally; emit `landed_items_with_build` and `landed_items_without_build` as companion transparency fields.
- **`land.landing` includes failed attempts:** Only `json_extract(payload, '$.result') = 'landed'` moved trunk; `squash-conflict` and `refused` rows must not be counted in `distinct_landed_items` or `landed_events`.
- **Existing Pulse tests query `Speed & Efficiency` by link role:** Keep `<a href="/performance">Speed & Efficiency</a>` untouched and mount the new card as a sibling `<article aria-label="Drain Efficiency">` in the Outcomes Row.
- **`TestUsageRoutesNeverExposePrices` enumerates `serve.go`:** Every `GET` route registered in `serve.go` is probed automatically; build the HTTP payload from priceless allowlist structs so zero `cost`/`usd` keys or `$€£¥` glyphs ever reach the wire.
- **Embedded bundle and pack mirror:** Rebuild `tools/tillr-view/web/dist/` locally on any `web/` change and run `just pack-sync` and `just pack-sync-test`, committing only the tracked `yolo-packs/tillr/` mirror and never force-adding the gitignored `web/dist/`.
