---
title: "Tiered storage and semantic event compaction: keeping state.db hot without deleting history"
status: draft
stage: DESIGN
updated: 2026-12-08
tags: [design, storage, compaction, sqlite, telemetry, archive, performance, drain]
summary: "Next-generation three-tier storage architecture separating hot operational state (state.db), high-frequency operational telemetry (telemetry.db), and cold terminal history (history.db plus compressed archives), paired with semantic compaction, time-bucketed rollups, and payload deduplication."
next: "Rule OQ-TS1 through OQ-TS5 to settle cross-tier read boundaries, terminal grace windows, cold archive retention, hot payload compression, and compaction scheduling."
vantage:
  status-chip: true
---

# Tiered storage and semantic event compaction: keeping `state.db` hot without deleting history

**Status:** 2026-12-08. Nothing built. Grounded against the repository tree at commit `5dfc0cb0` and live store measurements (`1.7 GB` `state.db`, `320 MB` WAL, `~792k` events in under 14 days).

> **In short.** Putting active scheduling state, high-frequency operational telemetry, and unbounded historical item logs into one SQLite file broke down under real drain load, and compacting by deleting rows throws away operational memory. Splitting storage into three independent tiers (a tiny hot `state.db`, a separate `telemetry.db` with time-bucketed rollups, and a cold `history.db` with semantic terminal summaries plus compressed full-fidelity archives) eliminates write-lock contention and keeps the hot working set under `50 MB` without losing history.

**Why it matters.** In under 14 days of live operation, `.tillr/state.db` grew to `1.7 GB` with a `320 MB` WAL and `~792k` events, triggering `SQLITE_BUSY` contention across loop writes, telemetry samplers, and read faces, while long-lived Observatory reads pin WAL checkpoints.

**The shape.** Three storage tiers with independent SQLite write locks and WAL files (`state.db`, `telemetry.db`, and `history.db` plus `.tillr/archive/`), connected by a crash-safe semantic compaction pipeline and content-addressed payload deduplication.

**Cost.** Multi-file store layout replaces the single-file assumption; historical queries require an explicit archive flag or endpoint; existing multi-GB `state.db` files run a one-time tier migration; and `tillr-store compact` replaces delete-only pruning with semantic summarization.

**Start at** [Section 3](#3-three-tier-storage-topology) for the tier split, then [Section 4](#4-compacting-by-compacting-summaries-rollups-and-deduplication) for how compaction preserves meaning instead of deleting it.

**Needs your ruling:** [`OQ-TS1`](#OQ-TS1), [`OQ-TS2`](#OQ-TS2), [`OQ-TS3`](#OQ-TS3), [`OQ-TS4`](#OQ-TS4), [`OQ-TS5`](#OQ-TS5).

**Reads with:** [Companion plan seed](./tiered-storage-and-event-compaction-plan.md) (seeded during design; incomplete while [`OQ-TS1`](#OQ-TS1) through [`OQ-TS5`](#OQ-TS5) are open), [Constant-time critical paths](./constant-time-critical-paths.md) (complementary query, index, filesystem, and Git complexity design), [Item-graph storage design](./tillr-storage.md) (prior single-DB vs per-item log evaluation), [Store checkpoint restart](../reference/store-checkpoint-restart.md) (WAL checkpoint and `readFence` mechanics), and [the tillr roadmap](../tillr/roadmap.md).

---

## 1. Terms, invariants, and scope

Three existing terms keep their meanings from [the tillr roadmap](../tillr/roadmap.md) and [the read-face timing design](./tillr-read-face-timing.md#1-terms-rulings-and-non-goals): **drain** (the scheduling loop in [`tools/tillr-drain/`](../../tools/tillr-drain/)), **gate** (the check runner in [`tools/tillr-gate/`](../../tools/tillr-gate/)), and **read face** (a read-only CLI command such as `tillr drain why` or `tillr watch status`). Six terms are defined here:

- **Write-ahead log (WAL)** *(standard database term; see [SQLite WAL mode](https://sqlite.org/wal.html))*: SQLite's append-only page journal (`-wal`) that lets readers run concurrently with one writer, until a checkpoint copies frames back into the main database file.
- **Hot working set** *(coined here)*: the active entities needed to plan, run, gate, land, watch, and monitor live work right now (non-terminal items, live run leases, active holds, open alert episodes, materialized current-state projections, and a bounded recent event tail).
- **Semantic compaction** *(coined here)*: collapsing a completed entity's fine-grained event stream into a structured summary record that preserves durable facts (outcomes, commit SHAs, costs, durations, verdicts, failure causes) while optionally sealing the full raw stream into compressed cold storage. Semantic compaction is explicitly not row deletion.
- **Telemetry rollup** *(standard observability term; see [OpenTelemetry Metrics Data Model](https://opentelemetry.io/docs/specs/otel/metrics/data-model/))*: aggregating raw per-tick metric samples into fixed time buckets (`count`, `min`, `p50`, `p95`, `max`, `sum`, error count) so long-term trends stay queryable in constant space.
- **Terminal grace window** *(coined here)*: the elapsed time after an item enters a terminal state (`landed`, `closed`, `superseded`, `resolved-elsewhere`) and clears trunk-proof containment during which its raw events remain in hot `state.db` to serve immediate audits, rollbacks, or Observatory drill-downs.
- **Content-addressed payload store** *(standard storage term; see [content-addressable storage](https://en.wikipedia.org/wiki/Content-addressable_storage))*: a table keyed by SHA-256 digest that stores one compressed copy of each large JSON payload so repeated briefs, plans, or snapshots are never duplicated inline across events.

### Governing invariants

1. **Compact by compacting, never by silent deletion.** No compaction pass may drop terminal item history or operational telemetry without first committing its structured summary (and, when enabled, its compressed cold archive bundle) and verifying durability.
2. **Hot paths touch only hot storage.** Every scheduling pass, run claim, landing attempt, watch rule evaluation on live state, and live Observatory refresh reads and writes only bounded hot tiers (`state.db`, and `telemetry.db` for live metrics). Hot paths never open `history.db` or decompress `.tillr/archive/`.
3. **Independent write locks per workload class.** High-frequency telemetry writes and background archival never contend for the SQLite write lock or WAL file used by operational item, run, and landing transitions.
4. **One writer, crash-safe handoff.** Every tier transition follows an idempotent copy, verify, seal, commit, evict sequence so a `SIGKILL` at any boundary leaves zero lost data and requires zero manual repair.

### Relationship to sibling storage and performance designs

- **[Constant-time critical paths](./constant-time-critical-paths.md)** fixes *algorithmic query and walk complexity* (materialized active projections, partial indexes, cursor-based delta readers, active lane directory indexing, bounded Git walks, and mechanical `EXPLAIN QUERY PLAN` plus `100k`-row scale-invariance guards). This design fixes *storage topology, write-lock isolation, semantic compaction, telemetry rollups, and payload deduplication*. The two designs are strictly complementary: constant-time projections eliminate full scans inside `state.db`, while tiered storage and semantic compaction keep `state.db` physically small (`<50 MB`), lock-free from telemetry, and checkpointable in milliseconds.
- **[Item-graph storage design](./tillr-storage.md)** evaluated per-item JSONL logs (`L` / S4) against multi-process SQLite behind `graphstore` (`A` / S2). This design operates directly on the SQLite storage layer (`S2`) and preserves full SQL queryability across hot, telemetry, and cold tiers without introducing a writer daemon. If S4 is later selected for item graphs, `telemetry.db`, `history.db`, and compressed cold archives remain directly reusable.

### Non-goals

- Replacing SQLite with an external database server (PostgreSQL, ClickHouse, or Redis).
- Changing `tillr-gate` check execution, Git worktree mechanics, or `graphpolicy` semantics.
- Implementing code or file-level migrations in this document (those stay parked in the [companion plan seed](./tiered-storage-and-event-compaction-plan.md) until [`OQ-TS1`](#OQ-TS1) through [`OQ-TS5`](#OQ-TS5) are settled).

---

## 2. Why the single-DB monolithic log broke down

Today, every `tillr` utility shares one SQLite WAL file (`.tillr/state.db`), opened through `store.Open` and `store.OpenRead` in [`tools/tillr/store/open.go`](../../tools/tillr/store/open.go) and mutated through serialized `IMMEDIATE` transactions in `store.WriteTx` ([`tools/tillr/store/write.go`](../../tools/tillr/store/write.go)). Over 69 relational tables live in that file across [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go), [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go), [`tools/tillr-run/schema/ddl/ddl.go`](../../tools/tillr-run/schema/ddl/ddl.go), [`tools/tillr-land/schema/ddl/ddl.go`](../../tools/tillr-land/schema/ddl/ddl.go), [`tools/tillr-drain/schema/ddl/ddl.go`](../../tools/tillr-drain/schema/ddl/ddl.go), and [`tools/tillr/watch/eval.go`](../../tools/tillr/watch/eval.go), alongside one append-only `events` table ([`tools/tillr/event/append.go`](../../tools/tillr/event/append.go)) guarded by `events_no_update` and `events_no_delete` triggers.

Putting everything in one database looked simple at day one. In live production, it failed in four compounding ways:

1. **Unbounded growth in `<14` days.** A live store accumulated **`1.7 GB`** in `state.db`, a **`320 MB`** WAL, and **`~792k` events** in under two weeks. Two sources dominate the byte and row volume:
   - **High-frequency operational telemetry** appended continuously to `events`: `drain.process-cpu` (`ProcessCPUKind` in [`process_cpu.go`](../../tools/tillr-drain/internal/procguard/process_cpu.go), sampled every minute with per-process arrays), `drain.read-face-timing` (`ReadFaceTimingKind` in [`sampler.go`](../../tools/tillr-drain/internal/readfacetiming/sampler.go)), `drain.heartbeat`, `drain.lane-cpu` (`LaneCPUKind` in [`lane_cpu.go`](../../tools/tillr-drain/internal/drainmodel/lane_cpu.go)), `drain.loop-pass` (`LoopPassKind` in [`loop_pass.go`](../../tools/tillr-drain/internal/storelog/loop_pass.go)), `drain.heavy-progress`, and over a dozen other housekeeping kinds listed in `housekeepingEventKinds` ([`tools/tillr-store/compact.go`](../../tools/tillr-store/compact.go)).
   - **Large, repeated inline JSON payloads** in `events` and auxiliary tables: `drain.inputs` snapshots, `drain.gate-plan` and `drain.gate-verdict` check payloads, `boundary.check` observations, `run.progress` and `run.finish` envelopes, `request_words`, and `alert_episodes.bundle_json`. Every item accumulates 50 to 500 events before landing, and none of them shrink after the item finishes.
2. **Single write-lock contention (`SQLITE_BUSY`).** Five separate processes write to `state.db`: `tillr-drain` (loop passes, run leases, heartbeats, CPU/timing samplers), `tillr-watch` (`store.OpenMigrated` in [`tools/tillr-watch/main.go`](../../tools/tillr-watch/main.go) writing `alert_episodes` and `alert_item_links`), `tillr-land` (`store.Open` in [`tools/tillr-land/main.go`](../../tools/tillr-land/main.go) writing `landings` and `landing_claims`), `tillr-item` (CLI mutations), and `tillr-store`. Every telemetry tick competes for the exact same SQLite write lock as a landing commit or a run lease claim.
3. **Hot working set drowned by cold history and WAL checkpoint stalls.** Active work is tiny (tens of active items, a handful of live runs and open alerts), yet its B-tree pages are interleaved with hundreds of thousands of terminal item rows and per-minute telemetry events. When `tillr-view` (`store.OpenRead` in [`tools/tillr-view/main.go`](../../tools/tillr-view/main.go)) or a slow read face holds a read snapshot over a `1.7 GB` file, it pins SQLite's WAL reader slots. `CheckpointOwner` ([`tools/tillr/store/checkpoint.go`](../../tools/tillr/store/checkpoint.go)) cannot restart the WAL, so `-wal` balloons to `320 MB`, slowing every subsequent read hash-table lookup and causing multi-second checkpoint stalls.
4. **Why delete-only compaction is the wrong answer.** Today's `tillr-store compact` ([`tools/tillr-store/compact.go`](../../tools/tillr-store/compact.go)) drops `events_no_delete`, dumps old rows to `events-through-<seq>-<date>.jsonl.gz`, deletes them from `events`, and runs `PRAGMA incremental_vacuum` or `VACUUM`. Deleting rows out of `events` breaks queryable history (you can no longer ask SQL for last month's landing rate, seat cost, or CPU trend without grepping gzipped JSONL files), still leaves `1.7 GB` of terminal rows across the other 68 tables, and requires disruptive bulk deletes under `state.db`'s live write lock.

---

## 3. Three-tier storage topology

Instead of one monolithic database serving three incompatible workloads, storage splits into three tiers under `.tillr/` with separate SQLite files, independent write locks, and independent WAL lifecycles:

```mermaid
flowchart LR
  subgraph Writers["Operational & Telemetry Writers"]
    D["tillr-drain loop"]
    L["tillr-land / tillr-item"]
    W["tillr-watch"]
    S["Telemetry samplers<br/>(CPU, timing, pass, heartbeat)"]
  end

  subgraph T1["Tier 1: Hot Operational DB (.tillr/state.db, <50 MB)"]
    H1["Active items, live runs & leases,<br/>open alerts, active holds,<br/>materialized projections,<br/>bounded hot event tail"]
  end

  subgraph T2["Tier 2: Telemetry DB (.tillr/telemetry.db)"]
    M1["Raw recent samples (24h)<br/>+ 5m / 1h / 1d rollups"]
  end

  subgraph T3["Tier 3: Cold History (.tillr/history.db + .tillr/archive/)"]
    C1["history.db: terminal_item_summaries,<br/>settled_alert_summaries,<br/>compaction_batches"]
    C2[".tillr/archive/: zstd full-fidelity<br/>item event bundles"]
  end

  subgraph Readers["Read Faces & Observatory"]
    R1["Live reads<br/>(tillr drain why, tillr-view Pulse)"]
    R2["History / archaeology<br/>(--include-history, Archive pages)"]
  end

  D --> T1
  L --> T1
  W --> T1
  S --> T2
  T1 -- "Semantic compaction<br/>(after grace window)" --> C1
  T1 -- "Seal raw events" --> C2
  R1 --> T1
  R1 --> T2
  R2 --> C1
  R2 -. "On-demand unpack" .-> C2
```

### 3.1 Tier 1: Hot Operational DB (`.tillr/state.db`)

- **Contains:** Strictly active operational state: non-terminal `items`, live `runs` and `lanes`, active `holds`, unsettled `landings` and `trunk_proofs`, open `alert_episodes`, runtime configuration (`drain_runtime_config`, `backend_windows`, `quota_pauses`), materialized current-state projections (aligned with [Constant-time critical paths](./constant-time-critical-paths.md#31-mechanism-1-incremental-materialized-projections-with-one-writer-discipline)), and a bounded hot tail of domain `events` (active items plus terminal items inside their grace window).
- **Target footprint:** `<50 MB` database file and `<8 MB` WAL, small enough to stay resident in OS page cache at all times.
- **Contention profile:** Zero telemetry writes and zero archive/vacuum churn. Only domain state transitions acquire `state.db`'s write lock.

### 3.2 Tier 2: Telemetry DB (`.tillr/telemetry.db`)

- **Contains:** All high-frequency operational metrics and loop bookkeeping events that previously flooded `state.db`: `drain.process-cpu`, `drain.read-face-timing`, `drain.heartbeat`, `drain.lane-cpu`, `drain.loop-pass`, `drain.fast-gate-timing`, `drain.heavy-progress`, `drain.capacity`, `drain.cgroup-pids`, `drain.tmp-usage`, `drain.backend-probe`, `drain.ci-probe-*`, `drain.live-env-*`, `drain.slot-idle*`, and `drain.store-busy`.
- **Structure:** Two table families inside `telemetry.db`:
  1. `telemetry_samples` (raw structured samples for the live operational window, default 24 hours, indexed by `(kind, subject_key, ts)`).
  2. `telemetry_rollups` (compact time-bucketed summaries at `5m`, `1h`, and `1d` granularity).
- **Contention profile:** Separate SQLite file, separate `-wal`, separate write lock. A slow CPU sampler, a burst of `drain.lane-cpu` writes, or a rollup compaction pass inside `telemetry.db` can never return `SQLITE_BUSY` to a run claim or landing in `state.db`.
- **Cross-tier reads:** How `tillr-watch` and `tillr-view` read both `state.db` and `telemetry.db` (separate read-only handles vs read-only `ATTACH DATABASE`) is settled by [`OQ-TS1`](#OQ-TS1).

### 3.3 Tier 3: Cold History DB (`.tillr/history.db`) and Compressed Archives (`.tillr/archive/`)

- **Contains two complementary artifacts:**
  1. **`.tillr/history.db` (Queryable Cold SQLite DB):** Holds compact **terminal item summary records** (`terminal_item_summaries`), **settled alert episode summaries** (`settled_alert_summaries`), **historical landing index rows** (`historical_landings`), and the compaction audit log (`compaction_batches`). Every completed item occupies roughly 1 to 2 KB instead of 50 to 500 event rows and dozens of auxiliary rows, so 10,000 landed items fit in `~15 MB` and remain instantly queryable with standard SQL.
  2. **`.tillr/archive/` (Compressed Cold Event Bundles):** Immutable zstd-compressed JSONL bundles (`items/<YYYY-MM>/<item_id>.jsonl.zst` or batch packs `batch-<batch_id>.jsonl.zst` with a byte-offset index in `history.db`) preserving every raw event and deduplicated payload for deep forensic archaeology.
- **Access boundary:** Hot operational code (`tillr-drain` planner, `tillr-land`, `tillr-watch` live evaluation, and `tillr-view` Pulse/Queue/Running views) never opens `history.db` or `.tillr/archive/`. Cold tiers are queried only on explicit history requests (`--include-history` on CLI faces, Observatory Archive and Item Story drill-down pages, or `tillr-trace` forensics).

---

## 4. Compacting by compacting: summaries, rollups, and deduplication

Compaction reduces storage size by changing representation from verbose per-tick logs to dense structured summaries and compressed bundles, never by silently discarding information.

### 4.1 Terminal-item semantic compaction

Once an item reaches a terminal state (`landed`, `closed`, `superseded`, `resolved-elsewhere`), has no live run leases or open holds, has cleared trunk-proof containment (for `landed` items, its `trunk_after` commit is an ancestor of `refs/tillr/green`), and has aged past the **terminal grace window** (default 7 days; settled in [`OQ-TS2`](#OQ-TS2)), the compactor collapses its entire hot footprint into one structured record in `history.db`:

| Field group | Preserved data in `terminal_item_summaries` |
| :--- | :--- |
| **Identity & lineage** | `item_id`, `title`, `intake_source`, `category`, `workflow`, `split_from`, `linked_alert_ids`, `created_at`, `terminal_at` |
| **Final outcome** | `terminal_state`, `close_reason`, `trunk_commit_sha`, `landed_at`, `green_proved_at`, `reverted_by_sha` (if ever reverted) |
| **Execution & cost** | `attempt_count`, `run_count`, `total_wall_ms`, `total_cpu_ms`, `tokens_by_seat_json` (input, output, thinking, cache-read), `backends_used_json` |
| **Verification & criteria** | `criteria_total`, `criteria_passed`, `final_gate_verdict`, `gate_duration_ms`, `fast_gate_runs`, `conflict_count`, `failure_causes_json` |
| **Compaction provenance** | `raw_event_count`, `first_event_seq`, `last_event_seq`, `compacted_at`, `archive_ref` (bundle path, byte offset, SHA-256) |

The summary computation is a **pure Go function** (`BuildTerminalSummary(itemSnapshot, rawEvents) (TerminalItemSummary, error)`) separated from all SQLite and filesystem effects. Given the same inputs, it produces byte-identical summary records and deterministic checksums.

Retention of the full-fidelity raw event bundle in `.tillr/archive/` alongside `terminal_item_summaries` (keep compressed forever vs expire after 180 days) is settled by [`OQ-TS3`](#OQ-TS3).

### 4.2 Telemetry summarization and rollups

High-frequency operational metrics inside `telemetry.db` follow a four-stage retention ladder that keeps recent data at full resolution and older data as compact statistical rollups:

| Resolution tier | Retention window (default) | Stored shape | Approximate size (1 year) |
| :--- | :--- | :--- | :--- |
| **Raw samples** | `24 hours` | One row per event in `telemetry_samples` (full JSON detail for live debugging and watch rules) | Bounded (`~5 MB` rolling) |
| **5-minute rollups** | `14 days` | One row per `(kind, subject_key, bucket_5m)`: `count`, `min`, `p50`, `p95`, `max`, `sum`, `error_count`, `max_payload_sample` | `~4 MB` |
| **1-hour rollups** | `90 days` | Aggregated from `5m` buckets per `(kind, subject_key, bucket_1h)` | `~2 MB` |
| **1-day rollups** | `Indefinite` | Aggregated from `1h` buckets per `(kind, subject_key, bucket_1d)` | `<1 MB/year` |

Every window and threshold is configurable in `.tillr.toml` with explicit units (`raw_retention_hours = 24`, `rollup_5m_days = 14`, `rollup_1h_days = 90`).

Specific metric mappings:

- `drain.process-cpu`: rolled up per `role` (`drain-loop`, `tillr-watch-wait`, `tillr-view-serve`) on `cpu_percent`.
- `drain.read-face-timing`: rolled up per `face` (`drain.why`, etc.) on `wall_ms`, `wal_bytes`, and non-zero `exit_code` / `timed_out` counts.
- `drain.loop-pass`: rolled up per `slowest_step` on `wall_ms` and `write_bytes`.
- `drain.lane-cpu`: rolled up per `category` (`agent`, `build`, `pre-gate`, `post-gate`, `staging/git`) on `cpu_time_ms` and `wall_ms`.
- `drain.heartbeat`: rolled up to heartbeat count and max inter-heartbeat gap per bucket (proving liveness history in 1 row per hour instead of 60+ rows per hour).

Once a bucket's rollup row is committed in `telemetry.db`, the expired raw samples (or expired finer-grain buckets) covered by that rollup are pruned in small batches (`5,000` rows per transaction), keeping `telemetry.db` bounded indefinitely without losing long-term trend visibility.

### 4.3 Payload compression and deduplication

Many events repeat identical or near-identical multi-kilobyte JSON documents (worker briefs, `drain.inputs` snapshots, `drain.gate-plan` check lists, `request_words` bodies, and `alert_episodes.bundle_json`). A content-addressed table removes both duplication and uncompressed JSON bloat:

```sql
CREATE TABLE IF NOT EXISTS payload_blobs (
  sha256     TEXT PRIMARY KEY,
  codec      TEXT NOT NULL,     -- 'zstd' | 'raw'
  raw_bytes  INTEGER NOT NULL,
  body       BLOB NOT NULL,
  created_at INTEGER NOT NULL
);
```

- **Threshold:** Payloads strictly smaller than `1024` bytes (default, configurable via `payload_compress_threshold_bytes`) stay inline as plain JSON text. Payloads at or above `1024` bytes are hashed (SHA-256 of canonical compact JSON), compressed with zstd, stored once in `payload_blobs`, and referenced by `payload_sha256` on the event row (leaving inline `payload` empty or carrying a small indexed header stub for fast `json_extract` keys).
- **Read transparency:** `store.Reader` resolves `payload_sha256` transparently when callers request full event payloads, while summary/index queries never decompress blobs.
- **Placement choice:** Whether `payload_blobs` applies immediately to hot `state.db` writes or only during compaction into `history.db` (preserving plain-text `sqlite3` inspection of hot `events`) is settled by [`OQ-TS4`](#OQ-TS4).

---

## 5. One-writer rules, crash-safe handoff, and migration path

### 5.1 One-writer ownership per tier

| Tier / artifact | Allowed writers | Reader access | Lock / coordination |
| :--- | :--- | :--- | :--- |
| **Tier 1: `.tillr/state.db`** | `tillr-drain` (loop + compactor eviction), `tillr-land`, `tillr-item`, `tillr-watch` (active alert episodes) | `store.OpenRead` (all read faces, `tillr-view`) | SQLite `IMMEDIATE` tx + process-local `writeQueue` + `CheckpointOwner` in `tillr-drain` |
| **Tier 2: `.tillr/telemetry.db`** | `tillr-drain` (samplers, loop-pass, lane-cpu, heartbeat, telemetry roller) | Read-only (`tillr-watch`, `tillr-view`, `tillr-trace`, `tillr-cli`) | Dedicated SQLite WAL + own `CheckpointOwner` (zero contention with `state.db`) |
| **Tier 3a: `.tillr/history.db`** | Compactor only (`tillr-store compact` or `tillr-drain` background compactor per [`OQ-TS5`](#OQ-TS5)) | Read-only (`--include-history`, Observatory archive pages, `tillr-trace`) | Single-flight compaction flock (`.tillr/compact.lock`); never written by hot loop |
| **Tier 3b: `.tillr/archive/`** | Compactor only | Read-only forensic unpack | Atomic `.writing` -> `fsync` -> `os.Rename` |

### 5.2 Crash-safe compaction and tier handoff protocol

No cross-database distributed transaction (`ATTACH DATABASE` write transaction) is ever used between `state.db` and `history.db`, because multi-DB SQLite writes degrade WAL concurrency and require master-journal recovery. Instead, compaction uses an idempotent, crash-safe five-phase handoff keyed by a deterministic `batch_id`:

1. **Select & plan (read-only on `state.db`):** Under `.tillr/compact.lock` (non-blocking flock; if another compactor holds it, exit cleanly with no error), read at most `200` eligible terminal items (ordered by `terminal_at ASC`) and their raw events via short read snapshots. Pure Go code computes each `TerminalItemSummary` and serializes the cold archive bundle.
2. **Write & seal cold archive (`.tillr/archive/`):** Stream raw events for the batch into `batch-<batch_id>.jsonl.zst.writing`, compute its SHA-256 digest, `fsync` the file, and atomically rename to `batch-<batch_id>.jsonl.zst`.
3. **Commit summaries to `history.db`:** In one transaction on `history.db`, `INSERT OR REPLACE` the `terminal_item_summaries` rows, `historical_landings` rows, and a `compaction_batches` row (`state = 'committed'`, `archive_sha256`, `item_ids`, `max_seq`). Verify row counts and commit.
4. **Evict compacted hot rows from `state.db`:** In bounded transactions of at most `500` rows per transaction (yielding `50 ms` between chunks if `writeQueue` has waiting hot writers), remove the compacted terminal items' raw events (never deleting the global `MAX(seq)` anchor row, so `event_head_seq` stays monotonic) and terminal auxiliary rows from `state.db`, recording `compacted_through_seq` in `state.db`'s `meta` table.
5. **Finalize & reclaim:** Mark the batch `state = 'evicted'` in `history.db`. Run a non-blocking `PRAGMA incremental_vacuum(200)` on `state.db` outside hot transactions so freed pages return gradually without locking out the drain loop.

**Crash recovery at every step:**

- Crash during Phase 1 or Phase 2: remove stale `.writing` temp files on next compactor start; `state.db` and `history.db` are untouched.
- Crash after Phase 2 before Phase 3 commit: orphaned archive file is overwritten or cleaned up by `batch_id` on retry; zero data lost.
- Crash after Phase 3 commit before Phase 4 finishes: `history.db` already holds the idempotent summaries (`state = 'committed'`). On next start, the compactor detects the incomplete batch, resumes Phase 4 eviction for any remaining hot rows, and advances the batch to `state = 'evicted'`.
- Crash during Phase 5: eviction is already durable; incremental vacuum resumes on the next cycle.

### 5.3 Triggers, degenerate cases, and forbidden behaviors

- **Triggers:**
  - Telemetry rollup runs on a fixed timer (`every 15 minutes` inside `tillr-drain`, or via `tillr-store compact --telemetry-only`).
  - Semantic item compaction runs on a bounded cadence (`every 15 minutes` or when `state.db` exceeds `50 MB`, per [`OQ-TS5`](#OQ-TS5)).
- **Degenerate inputs:**
  - *Empty store or zero eligible items:* Compactor exits cleanly in `O(1)` with `compacted_items = 0` and writes no archive file.
  - *Re-opened or reverted terminal item:* If a landed item is later reverted after compaction, the revert creates a new active item or records a `reverted_by_sha` update in `history.db` without needing to un-compact old raw events into `state.db`.
  - *Missing `history.db` or `telemetry.db` on read-only open:* Read faces treat an absent cold tier as empty history (returning zero historical rows, never failing or creating files on a read-only open).
  - *Corrupted cold archive bundle:* `tillr-store verify-archive` checks SHA-256 digests against `compaction_batches`; `history.db` summaries remain intact and readable even if a cold `.zst` bundle is missing.
- **Forbidden behaviors:**
  - Never delete an event or terminal item row from `state.db` without a verified `history.db` summary (or `telemetry.db` rollup) committed first.
  - Never delete the `MAX(seq)` anchor row in `state.db`'s `events` table.
  - Never run full blocking `VACUUM` on a live `state.db` while `tillr-drain` holds `CheckpointOwner`.
  - Never open `history.db` or decompress `.tillr/archive/` on a hot drain pass or live Observatory poll.
  - Never use cross-DB `ATTACH DATABASE` for write transactions.

### 5.4 Migration path for existing multi-GB `state.db` files

Existing stores (such as the live `1.7 GB` `state.db` with `~792k` events) cannot migrate inside a single startup transaction without blocking the drain loop for minutes. Migration runs as an explicit, resumable two-stage cutover (`tillr-store migrate-tiers --store .tillr/state.db`):

1. **Stage 1 (Live dual-tier bootstrap, zero downtime):** On upgrade, `tillr-drain` immediately creates `.tillr/telemetry.db` and routes all *new* telemetry writes (`drain.process-cpu`, `drain.read-face-timing`, `drain.heartbeat`, `drain.lane-cpu`, `drain.loop-pass`, etc.) to `telemetry.db`. This stops `state.db` growth on minute one.
2. **Stage 2 (Resumable backfill and shrink):** `tillr-store migrate-tiers` runs the same crash-safe batch protocol against historical rows in `state.db`:
   - Backfills historical telemetry events from `state.db` into `telemetry.db` rollups and evicts them in `5,000`-row chunks.
   - Summarizes all already-terminal items older than the grace window into `history.db` + `.tillr/archive/` and evicts their hot rows in `200`-item chunks.
   - Once `state.db` holds only the hot working set, an optional brief maintenance pause (`tillr-drain stop` -> `tillr-store compact --vacuum` -> `tillr-drain start`) rewrites the `1.7 GB` sparse file down to `<50 MB` and enables `PRAGMA auto_vacuum = INCREMENTAL` permanently.

---

## 6. Risks, trade-offs, and observable done state

### Risks and mitigations

| Risk | Mitigation |
| :--- | :--- |
| Splitting `telemetry.db` breaks existing `tillr-watch` rules or `tillr-view` queries that read `events` | Route telemetry reads through a unified store-reader facade (`ReadTelemetryWindow` / `ReadRollups`) and settle the read boundary cleanly in [`OQ-TS1`](#OQ-TS1). |
| Dropping `events_no_delete` during eviction weakens the append-only guarantee | Restrict eviction strictly to the compactor under `.tillr/compact.lock`, require a committed `compaction_batches` receipt in `history.db` before any eviction, and verify the invariant with conformance tests. |
| Summary schema evolves after old items were already compacted | Store `summary_schema_version` on `terminal_item_summaries` and keep compressed full-fidelity event bundles in `.tillr/archive/` ([`OQ-TS3`](#OQ-TS3)) so `tillr-store rebuild-history` can regenerate summaries at any future version. |
| Incremental vacuum leaves fragmentation over months | Monitor `freelist_count / page_count` in `tillr-store status`; run `PRAGMA incremental_vacuum` after every compaction cycle and alert via `tillr-watch` only if fragmentation exceeds `30%`. |

### Observable done state

An operator running a store that previously grew to `1.7 GB` and `320 MB` WAL observes:

- `tillr-store status` reports `state.db < 50 MB`, `state.db-wal < 8 MB`, active vs compacted item counts, `telemetry.db` raw + rollup bucket counts, and `history.db` summary count.
- Zero `SQLITE_BUSY` errors attributed to telemetry samplers or archival compaction in `drain.store-busy`.
- `tillr drain why`, `tillr watch status`, and `tillr-view` Pulse remain fast (`<50 ms` p95 in `drain.read-face-timing`) across months of continuous drain operation.
- Querying historical metrics (`tillr-trace cpu --days 30`) and historical items (`tillr item list --include-history` or Observatory Archive) returns complete, accurate answers from `telemetry.db` rollups and `history.db` summaries with zero missing items.

---

## 7. Open questions

1. 💬 **OQ-TS1: How should `tillr-watch` and `tillr-view` read across `state.db` and `telemetry.db`?**

   <!-- vantage: question id=OQ-TS1 leaning="Open telemetry.db as a separate read-only handle inside a unified Go store-reader facade rather than using SQLite ATTACH DATABASE, keeping WAL lifecycles and query plans completely independent." -->

   Option A opens `telemetry.db` as a second read-only `*sql.DB` handle behind a Go reader facade (`ReadTelemetryWindow`, `ReadRollups`). That keeps WAL reader slots and checkpoints strictly isolated between the two databases, at the cost of joining domain and telemetry data in Go where needed. Option B attaches `telemetry.db` read-only onto `state.db`'s read connection via `ATTACH DATABASE`, preserving cross-DB SQL joins but coupling read snapshot lifetimes across both WALs.

   _Leaning:_ Open `telemetry.db` as a separate read-only handle inside a unified Go store-reader facade rather than using SQLite `ATTACH DATABASE`, keeping WAL lifecycles and query plans completely independent.

   **Answer:**
   > _(empty)_

2. 💬 **OQ-TS2: What terminal grace window should keep finished items in hot `state.db` before semantic compaction?**

   <!-- vantage: question id=OQ-TS2 leaning="Keep terminal items in hot state.db for 7 days after terminal transition and green-ref containment (configurable in .tillr.toml), balancing immediate audit convenience against a small hot working set." -->

   Option A retains terminal items (`landed`, `closed`, `superseded`, `resolved-elsewhere`) in hot `state.db` for 7 days after terminal settlement and trunk-proof containment, so recent landings stay directly visible on hot views while keeping `state.db` well under `50 MB`. Option B compacts after 24 hours (or immediately upon green-ref containment), minimizing hot size further but sending yesterday's landings to `history.db` sooner.

   _Leaning:_ Keep terminal items in hot `state.db` for 7 days after terminal transition and green-ref containment (configurable in `.tillr.toml`), balancing immediate audit convenience against a small hot working set.

   **Answer:**
   > _(empty)_

3. 💬 **OQ-TS3: Should compressed full-fidelity event bundles in `.tillr/archive/` be retained permanently alongside `history.db` summaries?**

   <!-- vantage: question id=OQ-TS3 leaning="Retain zstd-compressed full-fidelity event bundles in .tillr/archive/ permanently by default (zero information loss, rebuildable summaries) with an optional operator-configured retention cap." -->

   Option A keeps zstd-compressed full-fidelity item event bundles in `.tillr/archive/` permanently by default alongside `history.db` summaries. At typical compression ratios (10x to 20x on repetitive JSON), a full year of raw events costs only tens of megabytes on disk and lets `tillr-store rebuild-history` regenerate summaries if schemas evolve. Option B expires raw cold bundles after 180 days while keeping `history.db` summaries forever.

   _Leaning:_ Retain zstd-compressed full-fidelity event bundles in `.tillr/archive/` permanently by default (zero information loss, rebuildable summaries) with an optional operator-configured retention cap.

   **Answer:**
   > _(empty)_

4. 💬 **OQ-TS4: Should content-addressed payload compression (`payload_blobs`) apply to hot `state.db` writes immediately, or only during compaction into `history.db`?**

   <!-- vantage: question id=OQ-TS4 leaning="Apply content-addressed zstd compression (above 1 KiB) to hot state.db writes immediately via payload_blobs, keeping small payloads inline as plain JSON and exposing a transparent reader." -->

   Option A deduplicates and zstd-compresses payloads at or above `1 KiB` immediately on write into `state.db`'s `payload_blobs` table, shrinking active WAL traffic and hot DB size right away while keeping payloads under `1 KiB` inline as plain JSON. Option B keeps hot `events.payload` as uncompressed plain JSON for direct `sqlite3` ad-hoc inspection and compresses payloads only when sealing into `history.db` and `.tillr/archive/`.

   _Leaning:_ Apply content-addressed zstd compression (above 1 KiB) to hot `state.db` writes immediately via `payload_blobs`, keeping small payloads inline as plain JSON and exposing a transparent reader.

   **Answer:**
   > _(empty)_

5. 💬 **OQ-TS5: Should semantic compaction and telemetry rollups run continuously inside `tillr-drain`, or only via explicit `tillr-store compact` runs?**

   <!-- vantage: question id=OQ-TS5 leaning="Run telemetry rollups and bounded semantic compaction automatically inside tillr-drain on a 15-minute low-priority cadence (yielding to hot writers), while keeping tillr-store compact as the manual CLI verb sharing the same engine." -->

   Option A runs both telemetry rollups and bounded semantic item compaction automatically inside `tillr-drain` every 15 minutes (in small chunks that yield to hot writers under `.tillr/compact.lock`), so stores stay under `50 MB` hands-free, while `tillr-store compact` invokes the exact same engine on demand. Option B keeps compaction strictly manual (`tillr-store compact`), requiring operators or cron to remember to run it before `state.db` grows.

   _Leaning:_ Run telemetry rollups and bounded semantic compaction automatically inside `tillr-drain` every 15 minutes (in small chunks that yield to hot writers under `.tillr/compact.lock`), while keeping `tillr-store compact` as the manual CLI verb sharing the same engine.

   **Answer:**
   > _(empty)_
