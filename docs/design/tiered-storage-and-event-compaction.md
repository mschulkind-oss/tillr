---
title: "Tiered storage and semantic event compaction: keeping state.db hot without deleting history"
status: accepted
stage: DECIDED
updated: 2026-12-23
tags: [design, storage, compaction, sqlite, telemetry, archive, performance, drain]
summary: "Next-generation three-tier storage architecture separating hot operational state (state.db), high-frequency operational telemetry (telemetry.db), and cold terminal history (history.db plus compressed archives), paired with semantic compaction, time-bucketed rollups, and payload deduplication."
next: "Author a fresh companion implementation plan against HEAD for the remaining partially landed (ts2–ts3 gaps) and unbuilt (ts4, ts4b, ts5–ts8) work using fresh replacement local task IDs ts-r2, ts-r3, ts-r4, ts-r4b, ts-r5, ts-r6, ts-r7, and ts-r8 (with After: none on ts-r2/ts-r3/ts-r4 because ts1 already landed on trunk), since retiring the prior plan's ts1–ts8/ts4b rows via Cancelled by ruling (designer reconciliation open to owner overturn) closes those IDs and planCompanionPlans skips finished task IDs."
vantage:
  status-chip: true
---

# Tiered storage and semantic event compaction: keeping `state.db` hot without deleting history

**Status:** 2026-12-16 (amended from 2026-12-09). Decided; Tier-2 telemetry foundations (`ts1`: `[storage]` settings in `tools/tillr/settings/storage.go` and `tools/tillr/telemetry/` rollup engine, read facades, and [`OQ-TS1`](#OQ-TS1) benchmark) and initial drain telemetry routing/upkeep landed on trunk (`044e972c`, `0bfda5b1`, `cc0042d0`), while Tier-1 `payload_blobs` deduplication and blob-eligible kind rollout (`ts4`, `ts4b`), Tier-3 `history.db`/`.tillr/archive/`, five-phase semantic compaction, cold-history read faces, and `migrate-tiers`/`status` (`ts5`–`ts8`) remain unbuilt. Originally grounded against the repository tree at commit `8214d549a8a9` and live store measurements (`1.7 GB` `state.db`, `320 MB` WAL, `~792k` events in under 14 days), with `payload_blobs` reader compatibility verified at `ff42e504`. In the [Decision Ledger](#decision-ledger), [`OQ-TS1`](#OQ-TS1) and [`OQ-TS5`](#OQ-TS5) are owner rulings from 2026-12-09, and [`OQ-TS2`](#OQ-TS2), [`OQ-TS3`](#OQ-TS3), [`OQ-TS4`](#OQ-TS4), [`D-TS6`](#D-TS6), and [`D-TS7`](#D-TS7) are designer's decisions applying standing rulings and standard engineering practice (not owner rulings); the owner may overturn any designer's decision.

> **In short.** Putting active scheduling state, high-frequency operational telemetry, and unbounded historical item logs into one SQLite file broke down under real drain load, and compacting by deleting rows throws away operational memory. Splitting storage into three independent tiers (a tiny hot `state.db`, a separate `telemetry.db` with time-bucketed rollups, and a cold `history.db` with semantic terminal summaries plus compressed full-fidelity archives) eliminates write-lock contention and keeps the hot working set under `50 MB` without losing history.

**Why it matters.** In under 14 days of live operation, `.tillr/state.db` grew to `1.7 GB` with a `320 MB` WAL and `~792k` events, triggering `SQLITE_BUSY` contention across loop writes, telemetry samplers, and read faces, while long-lived Observatory reads pin WAL checkpoints.

**The shape.** Three storage tiers with independent SQLite write locks and WAL files (`state.db`, `telemetry.db`, and `history.db` plus `.tillr/archive/`), connected by a crash-safe semantic compaction pipeline and content-addressed payload deduplication.

**Cost.** Multi-file store layout replaces the single-file assumption; historical queries require an explicit archive flag or endpoint; existing multi-GB `state.db` files run a one-time tier migration; and `tillr-store compact` replaces delete-only pruning with semantic summarization.

**Start at** [Section 3](#3-three-tier-storage-topology) for the tier split, then [Section 4](#4-compacting-by-compacting-summaries-rollups-and-deduplication) for how compaction preserves meaning instead of deleting it.

**Needs your ruling:** None. [`OQ-TS1`](#OQ-TS1) and [`OQ-TS5`](#OQ-TS5) are settled by owner rulings on 2026-12-09, and [`OQ-TS2`](#OQ-TS2) through [`OQ-TS4`](#OQ-TS4), [`D-TS6`](#D-TS6), and [`D-TS7`](#D-TS7) are settled as designer's decisions in the [Decision Ledger](#decision-ledger) (the owner may overturn any designer's decision).

**Reads with:** [Constant-time critical paths](./constant-time-critical-paths.md) (complementary query, index, filesystem, and Git complexity design), [Item-graph storage design](./tillr-storage.md) (prior single-DB vs per-item log evaluation), [Store checkpoint restart](../reference/store-checkpoint-restart.md) (WAL checkpoint and `readFence` mechanics), and [the tillr roadmap](../roadmap.md).

---

## 1. Terms, invariants, and scope

Three existing terms keep their meanings from [the tillr roadmap](../roadmap.md) and [the read-face timing design](../reference/tillr-read-face-timing.md#1-terms-rulings-and-non-goals): **drain** (the scheduling loop in [`tools/tillr-drain/`](../../tools/tillr-drain/)), **gate** (the check runner in [`tools/tillr-gate/`](../../tools/tillr-gate/)), and **read face** (a read-only CLI command such as `tillr drain why` or `tillr watch status`). Six terms are defined here:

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
- Implementing code or file-level migrations in this document (by designer reconciliation open to owner overturn, the prior companion plan's `ts1`–`ts8`/`ts4b` rows are retired via `Cancelled by ruling:`, so remaining file-level migrations require a fresh companion plan authored against `HEAD` using fresh replacement local task IDs `ts-r2`, `ts-r3`, `ts-r4`, `ts-r4b`, `ts-r5`–`ts-r8` because `planCompanionPlans` skips finished IDs).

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

- **Contains:** Strictly active operational state: non-terminal `items`, live `runs` and `lanes`, active `holds`, unsettled `landings` and `trunk_proofs`, open `alert_episodes`, runtime configuration (`drain_runtime_config`, `backend_windows`, `quota_pauses`, `drain_sessions`), materialized current-state projections (aligned with [Constant-time critical paths](./constant-time-critical-paths.md#31-mechanism-1-incremental-materialized-projections-with-one-writer-discipline)), low-frequency domain-state transition events whose readers require `state.db` transaction atomicity, `events.seq` ordering, or non-droppable durability (`drain.backend-probe`, `drain.ci-probe-error`, `drain.ci-probe-ok`, `drain.live-env-error`, `drain.live-env-ok`, and `drain.heavy-progress`; [`D-TS6`](#D-TS6)), and a bounded hot tail of domain `events` (active items plus terminal items inside their grace window).
- **Target footprint:** `<50 MB` database file and `<8 MB` WAL, small enough to stay resident in OS page cache at all times.
- **Contention profile:** Zero high-frequency telemetry writes and zero archive/vacuum churn. Only domain state transitions acquire `state.db`'s write lock.

### 3.2 Tier 2: Telemetry DB (`.tillr/telemetry.db`)

- **Contains:** All 12 high-frequency, droppable operational metrics and loop bookkeeping samples routed off `state.db`: `drain.process-cpu`, `drain.system-cpu`, `drain.read-face-timing`, `drain.lane-cpu`, `drain.loop-pass`, `drain.fast-gate-timing`, `drain.capacity`, `drain.cgroup-pids`, `drain.tmp-usage`, `drain.slot-idle`, `drain.slot-idle-cleared`, and `drain.store-busy` (plus legacy `drain.heartbeat` rows backfilled from older `state.db` files during migration; live loop heartbeats update `drain_sessions` in `state.db` via `refreshSession` in [`pass_observation.go`](../../tools/tillr-drain/drain/pass_observation.go) rather than appending `drain.heartbeat` events - `rg -n --fixed-strings 'drain.heartbeat' tools/tillr-drain/` returns no matches at `694bbe91`).
- **Tier-1 vs Tier-2 boundary ([`D-TS6`](#D-TS6), designer's decision; owner may overturn):** Four event families listed in legacy `housekeepingEventKinds` ([`tools/tillr-store/compact.go`](../../tools/tillr-store/compact.go)) are low-frequency **domain-state transitions** rather than high-frequency droppable telemetry and remain in Tier 1 (`state.db`), as codified in [`tools/tillr-drain/internal/telemetrydb/doc.go`](../../tools/tillr-drain/internal/telemetrydb/doc.go) and `TestIsTelemetryKindRoutesMigratedHousekeepingKinds` ([`tools/tillr/watch/telemetry_source_test.go`](../../tools/tillr/watch/telemetry_source_test.go)):
  1. **`drain.backend-probe`** (`ProbeBackendProvenance` in [`backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go) and `recordFalsifiedProbe` in [`closed_backend_probe.go`](../../tools/tillr-drain/internal/policy/closed_backend_probe.go)): appended inside a single `state.db` write transaction (`s.WriteTx`) that validates `closingOutcome` against `run.finish` and `backend_outcomes`, enforces `ExpectClosingSeq` CAS, transitions `backend_windows.closure_state` from `closed` to `open` via `statemachine.TransitionTx` and records the probe's `events.seq` as `probe_seq` in the `drain.backend-quota-reopened` (`BackendQuotaReopenedKind`) event payload via `ReopenBackendWindow` / `ReopenBackendWindowWithGen` (`runhistory.AppendEffectOn` in [`quota_window.go`](../../tools/tillr-drain/internal/policy/quota_window.go)), maps to `TopicBackendChanged` in `topicsForEvent` ([`notify.go`](../../tools/tillr/store/notify.go)), and is ordered directly by `events.seq` against `run.finish` in `QueryBackendProbes`, `ResolveInfrastructureClosed`, `closingRunRoute` ([`backend_probe_derive.go`](../../tools/tillr-drain/internal/policy/backend_probe_derive.go)), `ReadInfrastructureClosedFrom` ([`planner/backend_availability.go`](../../tools/tillr-drain/internal/planner/backend_availability.go)), and `alarms/` (`infrastructure` in [`alarms.go`](../../tools/tillr-drain/alarms/alarms.go) and `closedMover` in [`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go)). Moving it to `telemetry.db` would violate the no-cross-DB-write-transaction invariant ([Section 5.2](#52-crash-safe-compaction-and-tier-handoff-protocol)) and the drop-on-busy telemetry rule ([Section 5.3](#53-triggers-degenerate-cases-and-forbidden-behaviors)).
  2. **`drain.ci-probe-error` and `drain.ci-probe-ok`** (`recordProbeErrorTransition` and `maybeAppendProbeOK` in [`status.go`](../../tools/tillr-drain/internal/ciwatch/status.go), and `(*Watcher).recordTerminalPayload` alongside `drain.ci-run` in [`watcher.go`](../../tools/tillr-drain/internal/ciwatch/watcher.go)): edge-triggered state transitions deduplicated inside `state.db` transactions via `inProbeErrorState` and replayed by `hostedci.Read` ([`hostedci.go`](../../tools/tillr-drain/hostedci/hostedci.go)), `probeUnavailableTriageContext` ([`triage.go`](../../tools/tillr-drain/internal/ciwatch/triage.go)), `ReadHostedCIStatus` / `why` ([`ci_bridge.go`](../../tools/tillr-drain/drain/ci_bridge.go), [`why.go`](../../tools/tillr-drain/drain/why.go)), `readHostedCIStore` ([`hosted_ci.go`](../../tools/tillr-view/hosted_ci.go)), and `ci-watch-unavailable.toml` ([`tools/tillr-watch/rules/ci-watch-unavailable.toml`](../../tools/tillr-watch/rules/ci-watch-unavailable.toml)). Pruning raw rows after `raw_retention_hours = 24` or dropping a recovery transition on `SQLITE_BUSY` would erase active outage state or leave alerts wedged.
  3. **`drain.live-env-error` and `drain.live-env-ok`** (`handleEnvFault`, `clearEnvError`, and `seedEnvErrors` in [`coordinator.go`](../../tools/tillr-drain/internal/liverun/coordinator.go), calling `AppendLiveEnvEvent` in [`events.go`](../../tools/tillr-drain/internal/storelog/events.go); note `JudgmentSeen` is not used for live-env events - `rg -n 'JudgmentSeen' tools/tillr-drain/internal/liverun/` returns no matches at `694bbe91`): edge-triggered state transitions replayed on restart by `seedEnvErrors` and queried in `seq` order alongside `drain.live-run` in [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) and `live-env-unavailable.toml` ([`tools/tillr-watch/rules/live-env-unavailable.toml`](../../tools/tillr-watch/rules/live-env-unavailable.toml)). Moving them to a 24h-pruned, droppable tier would corrupt active outage state on restart or wedge alerts.
  4. **`drain.heavy-progress`** (`heavyStoreProgress.writeLocked` in [`heavy_progress_events.go`](../../tools/tillr-drain/heavyrun/heavy_progress_events.go)): trunk-proof execution lifecycle (`started`, `progress`, `ended`), read by `seq` in `CollectExclusiveState` / `AppendStoreTrunkProofBlockers` ([`running_agents.go`](../../tools/tillr-drain/internal/planner/running_agents.go)), `activeRestartBlockers` ([`why.go`](../../tools/tillr-drain/drain/why.go)), `heavyFaultAlarm` ([`alarms/trunk_proof.go`](../../tools/tillr-drain/alarms/trunk_proof.go)), `readTrunkStatusAndFixers` ([`tools/tillr/watch/escalation.go`](../../tools/tillr/watch/escalation.go)), `TopicQueueChanged` notifications in `topicsForEvent` ([`notify.go`](../../tools/tillr/store/notify.go)), `tillr-view` ([`statusline.go`](../../tools/tillr-view/statusline.go), [`control_room.go`](../../tools/tillr-view/control_room.go), [`cpu.go`](../../tools/tillr-view/cpu.go)), `tillr-trace` ([`cpu.go`](../../tools/tillr-trace/cpu.go)), `tillr-cli` ([`operator_brief_store.go`](../../tools/tillr-cli/operator_brief_store.go)), and three trunk-safety watch rules (`trunk-proof-lag.toml`, `trunk-proof-never-green.toml`, `trunk-red-no-repair.toml`). Dropping an `ended` event on `telemetry.db` write failure would wedge exclusive scheduling, alarms, and watch rules.
- **Structure:** Two table families inside `telemetry.db`:
  1. `telemetry_samples` (raw structured samples for the live operational window, default 24 hours, indexed by `(kind, subject_key, ts)`).
  2. `telemetry_rollups` (compact time-bucketed summaries at `5m`, `1h`, and `1d` granularity).
- **Contention profile:** Separate SQLite file, separate `-wal`, separate write lock. A slow CPU sampler, a burst of `drain.lane-cpu` writes, or a rollup compaction pass inside `telemetry.db` can never return `SQLITE_BUSY` to a run claim or landing in `state.db`.
- **Cross-tier reads:** `tillr-watch`, `tillr-view`, `tillr-trace`, and `tillr-cli` default to opening `telemetry.db` as a separate read-only `*sql.DB` handle behind a unified Go store-reader facade (`ReadTelemetryWindow`, `ReadRollups`) rather than using SQLite `ATTACH DATABASE`, keeping WAL reader slots, checkpoints, and query plans isolated (subject to engineering benchmark verification per [`OQ-TS1`](#OQ-TS1)).

### 3.3 Tier 3: Cold History DB (`.tillr/history.db`) and Compressed Archives (`.tillr/archive/`)

- **Contains two complementary artifacts:**
  1. **`.tillr/history.db` (Queryable Cold SQLite DB):** Holds compact **terminal item summary records** (`terminal_item_summaries`), **settled alert episode summaries** (`settled_alert_summaries`), **historical landing index rows** (`historical_landings`), and the compaction audit log (`compaction_batches`). Every completed item occupies roughly 1 to 2 KB instead of 50 to 500 event rows and dozens of auxiliary rows, so 10,000 landed items fit in `~15 MB` and remain instantly queryable with standard SQL.
  2. **`.tillr/archive/` (Compressed Cold Event Bundles):** Immutable zstd-compressed JSONL bundles (`items/<YYYY-MM>/<item_id>.jsonl.zst` or batch packs `batch-<batch_id>.jsonl.zst` with a byte-offset index in `history.db`) preserving every raw event and deduplicated payload for deep forensic archaeology.
- **Access boundary:** Hot operational code (`tillr-drain` planner, `tillr-land`, `tillr-watch` live evaluation, and `tillr-view` Pulse/Queue/Running views) never opens `history.db` or `.tillr/archive/`. Cold tiers are queried only on explicit history requests (`--include-history` on CLI faces, Observatory Archive and Item Story drill-down pages, or `tillr-trace` forensics).

---

## 4. Compacting by compacting: summaries, rollups, and deduplication

Compaction reduces storage size by changing representation from verbose per-tick logs to dense structured summaries and compressed bundles, never by silently discarding information.

### 4.1 Terminal-item semantic compaction

Once an item reaches a terminal state (`landed`, `closed`, `superseded`, `resolved-elsewhere`), has no live run leases or open holds, has cleared trunk-proof containment (for `landed` items, its `trunk_after` commit is an ancestor of `refs/tillr/green`), and has aged past the **terminal grace window** (default `7 days`, configurable via `terminal_grace_days = 7` in `.tillr.toml`; [`OQ-TS2`](#OQ-TS2)), the compactor collapses its entire hot footprint into one structured record in `history.db`:

| Field group | Preserved data in `terminal_item_summaries` |
| :--- | :--- |
| **Identity & lineage** | `item_id`, `title`, `intake_source`, `category`, `workflow`, `split_from`, `linked_alert_ids`, `created_at`, `terminal_at` |
| **Final outcome** | `terminal_state`, `close_reason`, `trunk_commit_sha`, `landed_at`, `green_proved_at`, `reverted_by_sha` (if ever reverted) |
| **Execution & cost** | `attempt_count`, `run_count`, `total_wall_ms`, `total_cpu_ms`, `tokens_by_seat_json` (input, output, thinking, cache-read), `backends_used_json` |
| **Verification & criteria** | `criteria_total`, `criteria_passed`, `final_gate_verdict`, `gate_duration_ms`, `fast_gate_runs`, `conflict_count`, `failure_causes_json` |
| **Compaction provenance** | `raw_event_count`, `first_event_seq`, `last_event_seq`, `compacted_at`, `archive_ref` (bundle path, byte offset, SHA-256) |

The summary computation is a **pure Go function** (`BuildTerminalSummary(itemSnapshot, rawEvents) (TerminalItemSummary, error)`) separated from all SQLite and filesystem effects. Given the same inputs, it produces byte-identical summary records and deterministic checksums.

Full-fidelity raw event bundles in `.tillr/archive/` are retained permanently by default alongside `terminal_item_summaries` (`archive_retention_days = 0`, meaning permanent, with an optional operator-configured positive day cap; [`OQ-TS3`](#OQ-TS3)) so history is never silently deleted and `tillr-store rebuild-history` can regenerate summaries if schemas evolve.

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

-- Added after addMissingColumns adds nullable events.payload_sha256 TEXT
-- (via store.RegisterPostColumnDDL so existing SchemaVersion <= 9 stores upgrade cleanly):
CREATE INDEX IF NOT EXISTS idx_events_payload_sha256
  ON events(payload_sha256) WHERE payload_sha256 IS NOT NULL;
```

- **Schema migration (`SchemaVersion` `9` -> `10`) and post-DDL definition validation:** [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go) bumps `SchemaVersion` from `9` to `10`. Fresh stores declare `payload_sha256 TEXT` on `events` and `payload_blobs` in `event.EventsDDL` ([`tools/tillr/event/append.go`](../../tools/tillr/event/append.go)). Existing `SchemaVersion <= 9` stores upgrade additively via `store.RegisterColumn` (`events.payload_sha256 TEXT`, applied by `addMissingColumns`) followed by `store.RegisterPostColumnDDL` (`idx_events_payload_sha256`), because `event.EventsDDL` executes before `addMissingColumns` in `migrate()`. `schemaDigest()` in [`tools/tillr/store/open.go`](../../tools/tillr/store/open.go) must include `postColumnMigrations()` in both its SHA-256 input and its cache-invalidation check so post-column DDL registrations cannot drift outside the applied-schema digest. Because SQLite `CREATE ... IF NOT EXISTS` and name-only `columnExists` in `addMissingColumns` preserve malformed pre-existing definitions, `migrate()` must validate the post-DDL definitions from SQLite metadata (`pragma_table_info`, `sqlite_master`, `pragma_index_info`) and refuse with a clear error when:
  - `payload_blobs` does not match the exact five columns, declared types, `NOT NULL` constraints, and `PRIMARY KEY` on `sha256` alone (`sha256 TEXT PRIMARY KEY`, `codec TEXT NOT NULL`, `raw_bytes INTEGER NOT NULL`, `body BLOB NOT NULL`, `created_at INTEGER NOT NULL`), or has missing or extra columns;
  - `events.payload_sha256` is missing, not `TEXT`, `NOT NULL`, or marked as a primary key;
  - `idx_events_payload_sha256` on `events` is missing, `UNIQUE`, not on `(payload_sha256)` alone, or lacks the `WHERE payload_sha256 IS NOT NULL` partial predicate.
  Out-of-band DDL mutations on an already-migrated store advance SQLite's `PRAGMA schema_version` cookie, invalidating `schemaCurrent` and forcing `migrate()` (and this validation) to re-run and refuse the malformed store.
- **Inline `events.payload` column semantics ([`D-TS7`](#D-TS7), designer's decision; owner may overturn):**
  - Inline event rows (`payload_sha256 IS NULL`) store full compact JSON text in `events.payload`.
  - Blob-backed event rows (`payload_sha256 IS NOT NULL`) **always** store the empty JSON object `'{}'` in inline `events.payload` (satisfying `TEXT NOT NULL DEFAULT '{}'` and `json_valid(payload) = 1`), **never** an empty string `''` and **never** a partial header stub. Partial header stubs are rejected because `tools/tillr/event/` is domain-agnostic and because, at `ff42e504`, `tools/` (excluding `yolo-packs/`) contains 519 production `json_extract(payload, ...)` / `json_extract(e.payload, ...)` sites over more than 110 distinct JSON paths (including arrays and nested objects such as `$.conflict_paths` in `priorSquashConflict` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) and `$.verify_feedback.findings` on `drain.refusal`), 8 SQLite partial expression indexes (`idx_events_payload_run_id` in [`tools/tillr/event/append.go`](../../tools/tillr/event/append.go) and 7 `drain-event-indexes` in [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go)), and 207 production Go files executing 446 raw SQL `SELECT ... payload ... FROM events` queries (including `readLandedAttemptsForItems` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `readAllocationsFor` in [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go), `ReadWindow` in [`tools/tillr/watch/tillr_source.go`](../../tools/tillr/watch/tillr_source.go), and [`tools/tillr-store/compact.go`](../../tools/tillr-store/compact.go)). Any partial stub would silently return `NULL` or zero-valued fields to unmigrated raw-SQL readers.
- **Threshold, shared-handle precedence, and explicit per-kind blob-eligibility gate ([`OQ-TS4`](#OQ-TS4), [`D-TS7`](#D-TS7), designer's decision; owner may overturn):**
  - `tools/tillr/event/` provides an explicit per-kind opt-in registry: `event.RegisterBlobEligible(kind string) error` (rejecting empty or unregistered kinds; idempotent for the same kind) and `event.IsBlobEligible(kind string) bool` (default `false`).
  - `event.AppendWithThreshold(ctx, tx, e, thresholdBytes)` (with `event.Append(ctx, tx, e)` delegating at `DefaultPayloadCompressThresholdBytes = 1024`) offloads a payload to `payload_blobs` **if and only if** `event.IsBlobEligible(e.Kind)` is `true`, `thresholdBytes > 0`, and `len(canonicalBytes) >= thresholdBytes`.
  - `tools/tillr/store` remains decoupled from `tools/tillr/settings` and never guesses `.tillr.toml` from a store file path (preserving explicit-path store access and custom `--store` locations). Instead, it exposes two explicit threshold surfaces:
    1. `store.WithPayloadCompressThreshold(bytes int64) OpenOption`: explicit per-handle override (`0` disables offloading for that handle; negative values return an error). In `openSharedWritable` ([`tools/tillr/store/share.go`](../../tools/tillr/store/share.go)), `shareKey` stays `{path, busy}` so single-writer connection pooling is preserved, and the caller's threshold option is applied onto the leased `*Store` handle after `(*sharedEntry).lease()` so an earlier opener's prototype never shadows a later caller's override.
    2. `store.SetPayloadCompressThreshold(path string, bytes int64) (restore func(), err error)`: per-canonical-store-path default registration (`0` disables offloading; negative values return an error), parallel to `store.CacheCommittedEvents` and `store.SetSQLiteTraceSlowSpan`, so long-lived processes with many internal `store.Open` call sites apply `settings.Storage.PayloadCompressThresholdBytes` uniformly without rewriting hundreds of call sites.
  - `(*Tx).Append` resolves the effective threshold in strict precedence order: an explicit `store.WithPayloadCompressThreshold` on the handle wins first, falling back to the per-canonical-path default registered via `store.SetPayloadCompressThreshold`, and finally to `event.DefaultPayloadCompressThresholdBytes` (`1024`).
  - Production wiring: `tools/tillr-drain` registers `settings.Storage.PayloadCompressThresholdBytes` when positive (so zero-valued test `drain.Config{}` keeps the `1024` default) at `(*Loop).Run` startup (with `defer restore()`), copies `l.cfg.PostLanding.Storage = next.Storage` and updates the registered threshold in `(*Loop).reloadSettingsOnLanding` ([`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)), and passes `store.WithPayloadCompressThreshold(repositorySettings.Storage.PayloadCompressThresholdBytes)` in `onceFace` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)), adding no field or mutex to `struct Loop`. Any other producer binary that later enrolls a blob-eligible kind in `ts-r4b` wires its loaded `settings.Storage.PayloadCompressThresholdBytes` through the same APIs before calling `event.RegisterBlobEligible`.
  - Payloads strictly smaller than `thresholdBytes`, or belonging to any event kind not registered with `event.RegisterBlobEligible`, stay inline as plain compact JSON (`payload_sha256 IS NULL`) so zero existing `json_extract(payload, ...)` readers, raw `SELECT payload FROM events` callers, or SQLite expression indexes regress silently.
  - **Hard opt-in invariant:** An event kind may only be registered with `event.RegisterBlobEligible` after every production reader of that kind resolves `payload_sha256` (through `store.Reader` or the shared resolver) and no production SQL query or expression index relies on `json_extract(payload, ...)` against that kind.
- **Canonicalization, hashing, and compression:** Before hashing and storage, the writer canonicalizes the JSON payload into deterministic compact JSON with sorted object keys while preserving exact numeric tokens (`json.NewDecoder` with `UseNumber()`, never routing integers above `2^53` through `float64`), computes its lowercase hex SHA-256 digest, compresses with `github.com/klauspost/compress/zstd` (`codec = 'zstd'`, or `codec = 'raw'` storing canonical uncompressed bytes when zstd output is not strictly smaller than `raw_bytes`), and executes `INSERT OR IGNORE INTO payload_blobs (sha256, codec, raw_bytes, body, created_at)`. Repeated identical payloads across events deduplicate to one `payload_blobs` row.
- **Read transparency and shared resolution:** `tools/tillr/event/` exports a shared payload decoder/resolver (`DecodePayloadBlob` / `ResolvePayload`) used by `store.Reader` (`Events`, `EventsSelected`, `EventsOfKind`, `EventsForObjects` — preserving its 400-object batching — through `events`, `selectedEvents`, and `queryEvents` in [`tools/tillr/store/read.go`](../../tools/tillr/store/read.go)), `sameEvent` in [`tools/tillr/store/eventcache.go`](../../tools/tillr/store/eventcache.go) (shared by [`tools/tillr/store/narrowcache.go`](../../tools/tillr/store/narrowcache.go), so cached blob-backed boundary events validate truthfully without thrashing the cache), and all six payload-reading queries in [`tools/tillr/watch/tillr_source.go`](../../tools/tillr/watch/tillr_source.go) (`ReadWindow`, all three queries in `syncKinds` including the batched cache-tail manual row scan that calls `decodeTillrObservationPayload` directly, `loadActiveSeedEvents`, and `deriveRule`) via a single-query `LEFT JOIN payload_blobs pb ON pb.sha256 = e.payload_sha256` (avoiding N+1 lookups). Non-store readers migrated in `ts-r4b` and cold-archive streaming in `ts-r5`/`ts-r6` reuse this exact resolver. If a row has `payload_sha256 IS NOT NULL` and the matching `payload_blobs` row is missing (or its codec is unknown, its zstd stream is corrupt, or decoded byte length disagrees with `raw_bytes`), the reader fails loudly with an explicit corruption error naming the SHA-256 digest and event `seq` rather than substituting `'{}'` or an empty payload.
- **Orphan `payload_blobs` pruning during Tier-1 eviction:** Only the five-phase Tier-1 compactor ([Section 5.2](#52-crash-safe-compaction-and-tier-handoff-protocol), Phase 4, under `.tillr/compact.lock`) deletes rows from `payload_blobs`. After evicting each bounded chunk of `events` rows, it collects the distinct non-NULL `payload_sha256` digests referenced by the evicted rows and deletes only those digests no longer referenced by any remaining `events` row (`DELETE FROM payload_blobs WHERE sha256 = ? AND NOT EXISTS (SELECT 1 FROM events WHERE payload_sha256 = ?)`), using `idx_events_payload_sha256` so each check is an `O(log N)` index probe rather than a full scan. Shared blobs still referenced by any uncompacted event row remain intact.
- **Hot write placement:** Content-addressed zstd compression applies immediately on hot `state.db` writes for blob-eligible kinds at or above `payload_compress_threshold_bytes` (default `1024`), shrinking active WAL traffic and hot DB size right away while keeping payloads strictly smaller than `1024` bytes (and unmigrated kinds) inline as plain JSON ([`OQ-TS4`](#OQ-TS4), [`D-TS7`](#D-TS7)).

---

## 5. One-writer rules, crash-safe handoff, and migration path

### 5.1 One-writer ownership per tier

| Tier / artifact | Allowed writers | Reader access | Lock / coordination |
| :--- | :--- | :--- | :--- |
| **Tier 1: `.tillr/state.db`** | `tillr-drain` (loop + compactor eviction), `tillr-land`, `tillr-item`, `tillr-watch` (active alert episodes) | `store.OpenRead` (all read faces, `tillr-view`) | SQLite `IMMEDIATE` tx + process-local `writeQueue` + `CheckpointOwner` in `tillr-drain` |
| **Tier 2: `.tillr/telemetry.db`** | `tillr-drain` (samplers, loop-pass, lane-cpu, telemetry roller) | Read-only (`tillr-watch`, `tillr-view`, `tillr-trace`, `tillr-cli`) | Dedicated SQLite WAL + own `CheckpointOwner` (zero contention with `state.db`) |
| **Tier 3a: `.tillr/history.db`** | Compactor only (`tillr-drain` automatic event-/threshold-driven upkeep and on-demand `tillr-store compact` sharing the same engine; [`OQ-TS5`](#OQ-TS5)) | Read-only (`--include-history`, Observatory archive pages, `tillr-trace`) | Single-flight compaction flock (`.tillr/compact.lock`); never written by hot loop |
| **Tier 3b: `.tillr/archive/`** | Compactor only | Read-only forensic unpack | Atomic `.writing` -> `fsync` -> `os.Rename` |

### 5.2 Crash-safe compaction and tier handoff protocol

No cross-database distributed transaction (`ATTACH DATABASE` write transaction) is ever used between `state.db` and `history.db`, because multi-DB SQLite writes degrade WAL concurrency and require master-journal recovery. Instead, compaction uses an idempotent, crash-safe five-phase handoff keyed by a deterministic `batch_id`:

1. **Select & plan (read-only on `state.db`):** Under `.tillr/compact.lock` (non-blocking flock; if another compactor holds it, exit cleanly with no error), read at most `200` eligible terminal items (ordered by `terminal_at ASC`) and their raw events via short read snapshots. Pure Go code computes each `TerminalItemSummary` and serializes the cold archive bundle.
2. **Write & seal cold archive (`.tillr/archive/`):** Stream raw events for the batch into `batch-<batch_id>.jsonl.zst.writing`, compute its SHA-256 digest, `fsync` the file, and atomically rename to `batch-<batch_id>.jsonl.zst`.
3. **Commit summaries to `history.db`:** In one transaction on `history.db`, `INSERT OR REPLACE` the `terminal_item_summaries` rows, `historical_landings` rows, and a `compaction_batches` row (`state = 'committed'`, `archive_sha256`, `item_ids`, `max_seq`). Verify row counts and commit.
4. **Evict compacted hot rows from `state.db`:** In bounded transactions of at most `500` rows per transaction (yielding `50 ms` between chunks if `writeQueue` has waiting hot writers), remove the compacted terminal items' raw events (never deleting the global `MAX(seq)` anchor row, so `event_head_seq` stays monotonic) and terminal auxiliary rows from `state.db`, prune any `payload_blobs` rows whose `sha256` (from the evicted chunk's distinct non-NULL `payload_sha256` values) is no longer referenced by any remaining `events` row via `idx_events_payload_sha256` ([Section 4.3](#43-payload-compression-and-deduplication)), and record `compacted_through_seq` in `state.db`'s `meta` table.
5. **Finalize & reclaim:** Mark the batch `state = 'evicted'` in `history.db`. Run a non-blocking `PRAGMA incremental_vacuum(200)` on `state.db` outside hot transactions so freed pages return gradually without locking out the drain loop.

**Crash recovery at every step:**

- Crash during Phase 1 or Phase 2: remove stale `.writing` temp files on next compactor start; `state.db` and `history.db` are untouched.
- Crash after Phase 2 before Phase 3 commit: orphaned archive file is overwritten or cleaned up by `batch_id` on retry; zero data lost.
- Crash after Phase 3 commit before Phase 4 finishes: `history.db` already holds the idempotent summaries (`state = 'committed'`). On next start, the compactor detects the incomplete batch, resumes Phase 4 eviction for any remaining hot rows, sweeps any unreferenced `payload_blobs` left orphaned by an interrupted chunk (via `idx_events_payload_sha256` in bounded chunks so no referenced blob is ever deleted), and advances the batch to `state = 'evicted'`.
- Crash during Phase 5: eviction is already durable; incremental vacuum resumes on the next cycle.

### 5.3 Triggers, degenerate cases, and forbidden behaviors

- **Triggers (event- and threshold-driven upkeep per [`OQ-TS5`](#OQ-TS5)):**
  - *Telemetry rollups:* Triggered automatically inside `tillr-drain` when raw sample count or age crosses its threshold (e.g., raw rows older than `raw_retention_hours = 24` or raw row count exceeding `50,000`), with a low-priority `15-minute` safety check and on-demand `tillr-store compact --telemetry-only`.
  - *Semantic item compaction:* Triggered automatically inside `tillr-drain` by event and threshold signals - when `state.db` exceeds `compaction_size_threshold_mb = 50`, `state.db-wal` exceeds `8 MB`, or eligible terminal items accumulate after settlement and green-ref containment past `terminal_grace_days = 7` - yielding to hot writers under `.tillr/compact.lock`, while `tillr-store compact` invokes the exact same engine on demand.
- **Failure paths:**
  - *Telemetry write failure (`SQLITE_BUSY` past `busy_timeout = 5000 ms` or disk I/O error):* Log the error and drop the telemetry sample; never stall, retry-loop, or crash the operational drain loop on `telemetry.db` failure.
  - *Background compaction error (lock held, archive I/O error, or `history.db` write failure):* Exit cleanly with no error if `.tillr/compact.lock` is held; on I/O or SQLite error, record a `drain.compaction-error` diagnostic and retry on the next upkeep trigger without pausing or failing the drain loop.
  - *Missing `payload_blobs` digest on read:* Return an explicit corruption error naming the missing SHA-256 digest; never silently substitute an empty payload.
- **Degenerate inputs:**
  - *Empty store or zero eligible items:* Compactor exits cleanly in `O(1)` with `compacted_items = 0` and writes no archive file. A telemetry rollup pass with zero samples past `raw_retention_hours` exits cleanly in `O(1)` with `rolled_up = 0`.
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

1. **Stage 1 (Live dual-tier bootstrap, zero downtime):** On upgrade, `tillr-drain` immediately creates `.tillr/telemetry.db` and routes all *new* high-frequency telemetry writes (`drain.process-cpu`, `drain.system-cpu`, `drain.read-face-timing`, `drain.lane-cpu`, `drain.loop-pass`, `drain.fast-gate-timing`, `drain.capacity`, `drain.cgroup-pids`, `drain.tmp-usage`, `drain.slot-idle`, `drain.slot-idle-cleared`, and `drain.store-busy`; [`D-TS6`](#D-TS6)) to `telemetry.db`. This stops telemetry-driven `state.db` growth on minute one.
2. **Stage 2 (Resumable backfill and shrink):** `tillr-store migrate-tiers` runs the same crash-safe batch protocol against historical rows in `state.db`:
   - Backfills historical telemetry events from `state.db` into `telemetry.db` rollups and evicts them in `5,000`-row chunks.
   - Summarizes all already-terminal items older than the grace window into `history.db` + `.tillr/archive/` and evicts their hot rows in `200`-item chunks.
   - Once `state.db` holds only the hot working set, an optional brief maintenance pause (`tillr-drain stop` -> `tillr-store compact --vacuum` -> `tillr-drain start`) rewrites the `1.7 GB` sparse file down to `<50 MB` and enables `PRAGMA auto_vacuum = INCREMENTAL` permanently.

---

## 6. Risks, trade-offs, and observable done state

### Risks and mitigations

| Risk | Mitigation |
| :--- | :--- |
| Splitting `telemetry.db` breaks existing `tillr-watch` rules or `tillr-view` queries that read `events` | Route telemetry reads through a unified Go store-reader facade (`ReadTelemetryWindow` / `ReadRollups`) backed by a separate read-only `*sql.DB` handle by default, validated by benchmark ([`OQ-TS1`](#OQ-TS1)). |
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

None. [`OQ-TS1`](#OQ-TS1) and [`OQ-TS5`](#OQ-TS5) were settled by owner rulings on 2026-12-09, and [`OQ-TS2`](#OQ-TS2) through [`OQ-TS4`](#OQ-TS4), [`D-TS6`](#D-TS6), and [`D-TS7`](#D-TS7) are settled as designer's decisions in the [Decision Ledger](#decision-ledger) below (the owner may overturn any designer's decision).

---

## Decision Ledger

In the ledger below, [`OQ-TS1`](#OQ-TS1) and [`OQ-TS5`](#OQ-TS5) are **owner rulings** (quoted verbatim from 2026-12-09). [`OQ-TS2`](#OQ-TS2), [`OQ-TS3`](#OQ-TS3), [`OQ-TS4`](#OQ-TS4), [`D-TS6`](#D-TS6), and [`D-TS7`](#D-TS7) are **designer's decisions** applying standing operating rulings ([Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)), this document's governing invariants, and standard engineering practice - not owner rulings; the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-TS1"></a>[OQ-TS1](#OQ-TS1) | **Owner ruling (delegated to engineering benchmark):** How `tillr-watch` and `tillr-view` read across `state.db` and `telemetry.db` (separate read-only `*sql.DB` handle vs `ATTACH DATABASE`) is an engineering detail to choose by benchmark (defaulting to isolated read-only handles): *"seems like an implementation question or something to be benchmarked, not for me to answer."* | 2026-12-09 | [Section 3](#3-three-tier-storage-topology) | Partial (`044e972c`: `tools/tillr/telemetry/` read facade and `BenchmarkReadHandleVsAttach` landed; full `ts3` reader audit remaining) |
| <a id="OQ-TS2"></a>[OQ-TS2](#OQ-TS2) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Retain terminal items (`landed`, `closed`, `superseded`, `resolved-elsewhere`) in hot `state.db` for a default grace window of `7 days` after terminal settlement and green-ref containment, configurable via `terminal_grace_days = 7` in `.tillr.toml` (rejected: `24 hours` or immediate compaction, which evicts recent landings sooner for negligible hot-size savings). | 2026-12-09 | [Section 4.1](#41-terminal-item-semantic-compaction) | Partial (`044e972c`: `terminal_grace_days = 7` setting landed; `ts6` compactor unbuilt) |
| <a id="OQ-TS3"></a>[OQ-TS3](#OQ-TS3) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Retain zstd-compressed full-fidelity event bundles in `.tillr/archive/` permanently by default (`archive_retention_days = 0`), with an optional operator-configured positive retention cap, upholding Governing Invariant #1 (zero silent deletion) and keeping `tillr-store rebuild-history` possible (rejected: expiring raw cold bundles after `180 days` by default). | 2026-12-09 | [Section 4.1](#41-terminal-item-semantic-compaction), [Section 6](#6-risks-trade-offs-and-observable-done-state) | Partial (`044e972c`: `archive_retention_days = 0` setting landed; `ts5`/`ts6` archive writer unbuilt) |
| <a id="OQ-TS4"></a>[OQ-TS4](#OQ-TS4) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Apply content-addressed zstd compression immediately on hot `state.db` writes via `payload_blobs` for blob-eligible event kinds ([`D-TS7`](#D-TS7)) at or above `1024` bytes (`payload_compress_threshold_bytes = 1024`), keeping payloads strictly smaller than `1024` bytes (and non-eligible kinds) inline as plain JSON and failing loudly on missing digests in `store.Reader` and shared resolvers; keep `tools/tillr/store` decoupled from `tools/tillr/settings` via explicit `store.WithPayloadCompressThreshold` (applied per leased handle in `openSharedWritable` without splitting `shareKey`) and `store.SetPayloadCompressThreshold` (per-canonical-path default registered by `tools/tillr-drain` on startup/reload and by producer binaries before enrolling kinds) rather than guessing `.tillr.toml` from store file paths or rewriting hundreds of `store.Open` call sites (rejected: compressing only during cold compaction into `history.db`, which leaves repeated multi-KiB payloads bloating active WAL traffic). | 2026-12-09 (refined 2026-12-16, 2026-12-23) | [Section 4.3](#43-payload-compression-and-deduplication) | Partial (`044e972c`: `payload_compress_threshold_bytes = 1024` setting landed; `ts-r4` substrate and `ts-r4b` kind rollout unbuilt) |
| <a id="OQ-TS5"></a>[OQ-TS5](#OQ-TS5) | **Owner ruling:** Run telemetry rollups and semantic item compaction automatically via intelligent event- and threshold-based upkeep (WAL/DB size, row count, and terminal settlement triggers, yielding to hot writers) rather than requiring explicit manual invocation, while keeping `tillr-store compact` as an on-demand verb sharing the same engine: *"event / thershold/whatever based upkeep is better than explicit. be intelligent."* | 2026-12-09 | [Section 4](#4-compacting-by-compacting-summaries-rollups-and-deduplication), [Section 5.3](#53-triggers-degenerate-cases-and-forbidden-behaviors) | Partial (`0bfda5b1`: telemetry upkeep landed; `ts6` semantic compaction upkeep unbuilt) |
| <a id="D-TS6"></a>[D-TS6](#D-TS6) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Route only the 12 high-frequency, droppable telemetry kinds (`drain.process-cpu`, `drain.system-cpu`, `drain.read-face-timing`, `drain.lane-cpu`, `drain.loop-pass`, `drain.fast-gate-timing`, `drain.capacity`, `drain.cgroup-pids`, `drain.tmp-usage`, `drain.slot-idle`, `drain.slot-idle-cleared`, `drain.store-busy`) to `.tillr/telemetry.db`, and keep the four low-frequency domain-state transition families (`drain.backend-probe`, `drain.ci-probe-error`/`drain.ci-probe-ok`, `drain.live-env-error`/`drain.live-env-ok`, and `drain.heavy-progress`) on Tier 1 `state.db` while keeping loop liveness on `drain_sessions` (no production `drain.heartbeat` event writer). Rejected: moving those four families to `telemetry.db` with own-DB dedupe or cross-DB `seq` correlation, which breaks atomic `backend_windows` reopen CAS, `events.seq` ordering against `run.finish`, and non-droppable durability under `24`-hour raw pruning and drop-on-busy telemetry semantics. | 2026-12-16 | [Section 3.1](#31-tier-1-hot-operational-db-tillrstatedb), [Section 3.2](#32-tier-2-telemetry-db-tillrtelemetrydb) | Built on `694bbe91` (`tools/tillr-drain/internal/telemetrydb/doc.go`, `tools/tillr-drain/internal/telemetry/system_cpu.go`, `tools/tillr/watch/telemetry_source_test.go`) |
| <a id="D-TS7"></a>[D-TS7](#D-TS7) | **Designer's decision (settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Blob-backed `events` rows (`payload_sha256 IS NOT NULL`) always store `'{}'` in inline `events.payload` (never `''` and never a partial header stub), and hot `payload_blobs` offloading is gated by an explicit per-kind opt-in registry (`event.RegisterBlobEligible` / `event.IsBlobEligible`) whose kinds may only be enrolled after all production readers resolve `payload_sha256` and no SQL query or expression index relies on `json_extract(payload, ...)` against that kind; unreferenced `payload_blobs` rows are pruned during Tier-1 compaction eviction ([Section 5.2](#52-crash-safe-compaction-and-tier-handoff-protocol), Phase 4) via `idx_events_payload_sha256`. Rejected: unconditional `>= 1024`-byte offloading with empty `payload` or a partial header stub, which silently returns `NULL` or truncated structs across 519 production `json_extract(payload, ...)` sites, 446 raw `SELECT ... payload ... FROM events` queries in 207 files, and 8 SQLite partial expression indexes on `ff42e504`, or SQLite `VIEW` + custom scalar function wrappers (which break external SQLite readers, `LastInsertId()` on `INSTEAD OF INSERT`, and expression indexes). | 2026-12-16 | [Section 4.3](#43-payload-compression-and-deduplication), [Section 5.2](#52-crash-safe-compaction-and-tier-handoff-protocol) | Unbuilt (`ts4`, `ts4b`, `ts6`) |
