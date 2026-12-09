---
title: "Tiered storage and semantic event compaction: companion plan seed"
status: draft
stage: DESIGN
updated: 2026-12-09
tags: [plan-seed, storage, compaction, sqlite, telemetry, archive, performance, drain]
summary: "Implementation-plan seed parked during the tiered-storage and semantic-compaction design wave. OQ-TS1 and OQ-TS5 are settled by owner rulings and OQ-TS2 through OQ-TS4 as designer's decisions in the parent design; ready for the planner to survey HEAD and complete into a build plan."
depends-on:
  - ./tiered-storage-and-event-compaction.md
vantage:
  status-chip: true
---

# Tiered storage and semantic event compaction: companion plan seed

**Status:** 2026-12-09. Seeded during design; not a hand-off yet, ready for the planner to complete against `HEAD` now that the parent design is `DECIDED` ([`OQ-TS1`](./tiered-storage-and-event-compaction.md#OQ-TS1) and [`OQ-TS5`](./tiered-storage-and-event-compaction.md#OQ-TS5) settled by owner rulings; [`OQ-TS2`](./tiered-storage-and-event-compaction.md#OQ-TS2) through [`OQ-TS4`](./tiered-storage-and-event-compaction.md#OQ-TS4) settled as designer's decisions in the [Decision Ledger](./tiered-storage-and-event-compaction.md#decision-ledger)).

**Precedence:** [The tiered-storage and semantic-compaction design](./tiered-storage-and-event-compaction.md) owns all behavioral and architectural rulings. This seed only parks file-level hints, schema sketches, and planner notes that surfaced during design.

---

## 1. Implementation slices (unblocked)

### Slice A: Telemetry DB (`.tillr/telemetry.db`) and rollup engine

Follows [`OQ-TS1`](./tiered-storage-and-event-compaction.md#OQ-TS1) (owner ruling: choose by benchmark, defaulting to a separate read-only `*sql.DB` handle behind a unified Go store-reader facade) and [`OQ-TS5`](./tiered-storage-and-event-compaction.md#OQ-TS5) (owner ruling: automatic event- and threshold-driven upkeep inside `tillr-drain`, sharing the same engine with `tillr-store compact`).

- New package candidate: `tools/tillr/telemetry/` (dedicated SQLite WAL open/migrate, `telemetry_samples`, `telemetry_rollups`, pure rollup reducer for `5m` / `1h` / `1d` buckets, and bounded batch pruner).
- Telemetry event producers to redirect from `state.db` to `telemetry.db`:
  - [`tools/tillr-drain/internal/procguard/process_cpu.go`](../../tools/tillr-drain/internal/procguard/process_cpu.go) (`drain.process-cpu`).
  - [`tools/tillr-drain/internal/readfacetiming/sampler.go`](../../tools/tillr-drain/internal/readfacetiming/sampler.go) (`drain.read-face-timing`).
  - [`tools/tillr-drain/internal/drainmodel/lane_cpu.go`](../../tools/tillr-drain/internal/drainmodel/lane_cpu.go) (`drain.lane-cpu`).
  - [`tools/tillr-drain/internal/storelog/loop_pass.go`](../../tools/tillr-drain/internal/storelog/loop_pass.go) (`drain.loop-pass`).
  - Heartbeat and remaining `housekeepingEventKinds` listed in [`tools/tillr-store/compact.go`](../../tools/tillr-store/compact.go).
- Telemetry readers to migrate onto the unified reader facade:
  - [`tools/tillr/watch/tillr_source.go`](../../tools/tillr/watch/tillr_source.go) (`ReadWindow`).
  - [`tools/tillr-view/control_room.go`](../../tools/tillr-view/control_room.go) and [`tools/tillr-view/control_room_metrics.go`](../../tools/tillr-view/control_room_metrics.go).
  - [`tools/tillr-trace/cpu.go`](../../tools/tillr-trace/cpu.go).
  - [`tools/tillr-cli/operator_brief_store.go`](../../tools/tillr-cli/operator_brief_store.go).

### Slice B: Cold History DB (`.tillr/history.db`), semantic summary builder, and compressed archives

Follows [`OQ-TS2`](./tiered-storage-and-event-compaction.md#OQ-TS2) (`7-day` default terminal grace window, configurable via `terminal_grace_days = 7`), [`OQ-TS3`](./tiered-storage-and-event-compaction.md#OQ-TS3) (permanent zstd-compressed `.tillr/archive/` bundles by default, optional `archive_retention_days` cap), and [`OQ-TS5`](./tiered-storage-and-event-compaction.md#OQ-TS5) (owner ruling: automatic event- and threshold-driven upkeep inside `tillr-drain` yielding to hot writers, plus on-demand `tillr-store compact`).

- New package candidate: `tools/tillr/history/` (dedicated SQLite open/migrate for `history.db`: `terminal_item_summaries`, `settled_alert_summaries`, `historical_landings`, `compaction_batches`).
- Pure summary builder: `BuildTerminalSummary(itemSnapshot, rawEvents) (TerminalItemSummary, error)` with deterministic JSON field ordering and `summary_schema_version`.
- Archive writer and verifier: zstd-compressed JSONL bundles (`batch-<batch_id>.jsonl.zst`) using atomic `.writing` -> `fsync` -> `os.Rename`, reusing the atomic pattern already proven in [`tools/tillr-store/compact.go`](../../tools/tillr-store/compact.go).
- Replace delete-only compaction in [`tools/tillr-store/compact.go`](../../tools/tillr-store/compact.go) with the five-phase copy, verify, seal, commit, evict engine guarded by `.tillr/compact.lock`, and add `tillr-store verify-archive` and `tillr-store rebuild-history`.
- Explicit history read surfaces:
  - Add `--include-history` support to `tillr-item` list/show faces in [`tools/tillr-item/internal/cli/`](../../tools/tillr-item/internal/cli/).
  - Wire archive pagination endpoints in [`tools/tillr-view/`](../../tools/tillr-view/) to query `history.db` directly (coordinating with [`OQ-CT4`](./constant-time-critical-paths.md#OQ-CT4)).

### Slice C: Content-addressed payload deduplication (`payload_blobs`)

Follows [`OQ-TS4`](./tiered-storage-and-event-compaction.md#OQ-TS4) (immediate content-addressed zstd compression on hot `state.db` writes at `>= 1024` bytes, keeping `< 1024`-byte payloads inline as plain JSON and failing loudly on missing digest reads).

- Schema additions in [`tools/tillr/event/append.go`](../../tools/tillr/event/append.go) and [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go): `payload_blobs(sha256 PRIMARY KEY, codec, raw_bytes, body BLOB, created_at)` and nullable `payload_sha256` column on `events`.
- Transparent decompression in [`tools/tillr/store/read.go`](../../tools/tillr/store/read.go) (and event caches in [`tools/tillr/store/eventcache.go`](../../tools/tillr/store/eventcache.go) / [`narrowcache.go`](../../tools/tillr/store/narrowcache.go)).
- Check Go zstd dependency policy (`github.com/klauspost/compress/zstd` vs `compress/gzip` if zero new dependencies is preferred; verify existing `go.mod` entries before adding a dependency).

### Slice D: Existing store migration (`tillr-store migrate-tiers`) and observability

Follows [`OQ-TS1`](./tiered-storage-and-event-compaction.md#OQ-TS1) through [`OQ-TS5`](./tiered-storage-and-event-compaction.md#OQ-TS5) in the parent design's [Decision Ledger](./tiered-storage-and-event-compaction.md#decision-ledger).

- Add `tillr-store migrate-tiers --store <path>` in [`tools/tillr-store/`](../../tools/tillr-store/) for resumable two-stage cutover of existing multi-GB `state.db` files.
- Extend `tillr-store status` to report per-tier sizes (`state.db`, `state.db-wal`, `telemetry.db`, `history.db`, `.tillr/archive/`), `freelist_count / page_count`, active vs compacted item counts, and last compaction batch state.
- Add conformance and crash-recovery tests killing the compactor between every phase (Phase 1 through Phase 5) to verify zero data loss and idempotent resume.

---

## 2. Notes for the future planner

- Check whether `github.com/klauspost/compress` is already present in `tools/tillr/go.mod` or `tools/tillr-store/go.mod` before choosing zstd vs gzip for `payload_blobs` and `.tillr/archive/`.
- Audit every `tools/tillr-watch/rules/*.toml` rule that references `housekeepingEventKinds` (`drain.process-cpu`, `drain.read-face-timing`, `drain.loop-pass`, `drain.heavy-progress`, `drain.cgroup-pids`, `drain.tmp-usage`, `drain.store-busy`) so the `telemetry.db` reader facade satisfies every rule's window and field expectations.
- Check whether `tools/tillr/store/checkpoint.go` (`CheckpointOwner`) can be instantiated per SQLite file path cleanly so `state.db` and `telemetry.db` each have independent checkpoint cycles without sharing lock paths.
- Coordinate Slice A and Slice B with [Constant-time critical paths](./constant-time-critical-paths.md) so [`OQ-CT2`](./constant-time-critical-paths.md#OQ-CT2) (telemetry rings) and [`OQ-TS1`](./tiered-storage-and-event-compaction.md#OQ-TS1) / [`OQ-TS5`](./tiered-storage-and-event-compaction.md#OQ-TS5) do not implement duplicate telemetry tables.
