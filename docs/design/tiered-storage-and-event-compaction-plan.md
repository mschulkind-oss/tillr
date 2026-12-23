---
title: "Tiered storage and semantic event compaction - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-23
planning-actions: none
depends-on:
  - tiered-storage-and-event-compaction.md
tags: [plan, storage, sqlite, compaction, telemetry, archive, performance, drain]
summary: "Fresh implementation plan against 3537bed9b836829a43a22f16795490721fc858ee for the remaining Tier-2 gaps, payload-blob rollout, cold history, semantic compaction, read faces, and migration/status tooling."
---

# Tiered storage and semantic event compaction - implementation plan

**Design:** [`tiered-storage-and-event-compaction.md`](./tiered-storage-and-event-compaction.md)

**Tree surveyed at:** `3537bed9b836829a43a22f16795490721fc858ee` (2026-12-22)

This plan owns the remaining implementation of the decided three-tier design. The original `ts1`–`ts8` and `ts4b` task identities are retired; the replacement identities below are intentionally fresh so completed `ts1` work is not re-dispatched and later plan reconciliation can see only the remaining work.

## Ground truth on the surveyed tree

- **Tier-2 foundations have landed.** The seven `[storage]` retention and compaction settings are strict and tested in [`tools/tillr/settings/storage.go`](../../tools/tillr/settings/storage.go). [`tools/tillr/telemetry/`](../../tools/tillr/telemetry/) owns `telemetry_samples`, five-minute/hour/day rollups, retention compaction, and separate read handles. [`tools/tillr-drain/internal/telemetrydb/`](../../tools/tillr-drain/internal/telemetrydb/) and [`tools/tillr-drain/internal/upkeep/telemetry.go`](../../tools/tillr-drain/internal/upkeep/telemetry.go) provide the sibling database, writer, independent checkpoint owner, and event/threshold rollup upkeep. The design's Tier-2 benchmark and initial routing are therefore prerequisites, not tasks to reconstruct.
- **The Tier-2 writer and reader boundary is only partially complete.** Production writers use `telemetrydb.AppendSample` for the twelve high-churn kinds named by [`D-TS6`](./tiered-storage-and-event-compaction.md#D-TS6), while the comments and hard-coded path derivation in `telemetrydb`, `upkeep`, `watch`, `view`, `trace`, and CLI readers still need one audited boundary. `drain.system-cpu` is already implemented in [`tools/tillr-drain/internal/telemetry/system_cpu.go`](../../tools/tillr-drain/internal/telemetry/system_cpu.go), but the `telemetrydb` package contract comment does not yet enumerate the complete ruled set. Mixed reads must retain Tier-1 kinds such as `drain.heavy-progress`; they must not route them into the droppable Tier-2 retention policy.
- **Payload blob offloading is unbuilt.** Store schema version `9`, [`tools/tillr/event/append.go`](../../tools/tillr/event/append.go), and [`tools/tillr/store/write.go`](../../tools/tillr/store/write.go) still write every event inline. There is no `events.payload_sha256`, `payload_blobs`, blob eligibility registry, threshold option, or shared resolver yet. The plan therefore keeps substrate and per-kind rollout as separate tasks and reviews the raw-SQL readers before any kind is opted in.
- **Cold history is unbuilt.** There is no `history.db`, summary schema, archive manifest, compaction batch receipt, compaction lock, or crash-safe five-phase handoff. [`tools/tillr-store/compact.go`](../../tools/tillr-store/compact.go) remains a delete-first gzip JSONL pruner with a broad `housekeepingEventKinds` list; it is incompatible with the decided semantic compaction contract and must be replaced, not extended.
- **Cold read and operator faces are unbuilt.** No `--include-history` surface, history summary reader, `tillr-store migrate-tiers`, `rebuild-history`, `verify-archive`, or tier-aware `status` report exists. Read-only opens do not yet know how to treat missing cold databases.

## Standing rules for every build task

- A task that changes `tools/tillr*` runs `just format` and `just pack-sync` and commits the corresponding `yolo-packs/tillr/files/local/share/tillr/` tree in the same candidate.
- A task that changes `tools/tillr-drain/` runs `go -C tools/tillr-drain test . -run '^TestArchitecture$'`; new domain packages belong under `internal/<package>`, and no task adds a field or mutex to `struct Loop`.
- No task uses `ATTACH DATABASE` for writes, performs a live full `VACUUM`, deletes cold history silently, or removes the `MAX(seq)` event anchor.
- No task opens `history.db` or decompresses `.tillr/archive/` on a hot drain or live Observatory read. Missing cold artifacts are empty only for read-only history requests and are never created by a reader.
- Each verification command below is intentionally targeted. The landing gate owns broad and whole-module regression runs.

## Tasks

### Task ts-r2: Finish and lock down the Tier-2 writer boundary and automatic upkeep

Audit the complete production producer list against the exact [`D-TS6`](./tiered-storage-and-event-compaction.md#D-TS6) set in [`tools/tillr-drain/`](../../tools/tillr-drain/): `drain.process-cpu`, `drain.system-cpu`, `drain.read-face-timing`, `drain.lane-cpu`, `drain.loop-pass`, `drain.fast-gate-timing`, `drain.capacity`, `drain.cgroup-pids`, `drain.tmp-usage`, `drain.slot-idle`, `drain.slot-idle-cleared`, and `drain.store-busy`. Centralize the allowlist and one `state.db`-to-`telemetry.db` path resolver so writers and upkeep cannot drift, and make the package contract and tests enumerate all twelve kinds. Route no other event kind into Tier 2: loop liveness remains in `drain_sessions`, and the four non-droppable domain-state families named by `D-TS6` remain in `state.db`.

Make retention values come from `settings.Storage` rather than the duplicated constants in `internal/upkeep/telemetry.go` while preserving the established `24h / 14d / 90d` defaults and row-count trigger. Keep the existing non-fatal failure contract: telemetry open, append, rollup, checkpoint, and `SQLITE_BUSY` failures are reported and dropped without pausing the drain loop. Add a positive test for all twelve routed kinds and negative tests proving the domain-state families cannot be classified as telemetry.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** One exported or package-private classifier in `tools/tillr-drain/internal/telemetrydb/` recognizes exactly the twelve `D-TS6` kinds, and every production sampler uses `telemetrydb.AppendSample` or a typed wrapper rooted there; the tests fail on both an omitted kind and an extra kind.
  - **c2:** `telemetrydb`, `internal/upkeep/telemetry.go`, and their callers derive the same database path through one resolver; `settings.Storage.RawRetentionHours`, `Rollup5mDays`, and `Rollup1hDays` drive upkeep, with the design defaults preserved.
  - **c3:** Upkeep continues after telemetry open/write/rollup/checkpoint failures, reports a diagnostic, and never retries inside the operational hot loop. Tests cover row-count and age triggers, independent checkpointing, and the no-cross-database transaction invariant.
  - **c4:** `drain.backend-probe`, CI/live-environment probe transitions, and `drain.heavy-progress` remain on Tier 1 and no production `drain.heartbeat` writer is introduced; `TestArchitecture`, `just format`, and `just pack-sync` pass.
- **Verify:** `go -C tools/tillr-drain test ./internal/telemetrydb ./internal/upkeep -run 'Test.*(Telemetry|Retention|Rollup|Kind|Route|Checkpoint|Failure)' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`

### Task ts-r3: Complete the Tier-2 reader audit and isolate hot reads from cold history

Replace ad hoc `filepath.Join(..., "telemetry.db")` construction in `tools/tillr-watch`, `tools/tillr-view`, `tools/tillr-trace`, `tools/tillr-cli`, and `tools/tillr-drain/internal/drainmodel` with the same read-path contract and optional read-only handle resolution used by the Tier-2 facade. Audit every production reader of a `D-TS6` kind so it reads raw samples or rollups from `telemetry.db`; audit mixed readers separately so Tier-1 domain kinds such as `drain.heavy-progress` continue to come from `state.db`.

Preserve the separate-handle default selected by [`OQ-TS1`](./tiered-storage-and-event-compaction.md#OQ-TS1). A missing `telemetry.db` returns an empty telemetry result on a read-only open. Readers that need old windows select a rollup resolution rather than scanning all raw samples, and the tests assert that no hot face opens `history.db` or touches archive paths.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** All production `D-TS6` reads named by the audit use `ReadTelemetryWindow` or `ReadRollups` through a shared path/helper boundary; production code contains no independent fallback that silently reads the same kind from `state.db`.
  - **c2:** Mixed CPU, control-room, and trace queries preserve `drain.heavy-progress` on Tier 1 while reading `drain.lane-cpu` and `drain.fast-gate-timing` on Tier 2, and their tests prove equivalent recent-window output.
  - **c3:** A missing or not-yet-migrated `telemetry.db` is an empty result for read-only callers, and an older rollup-only window uses `ReadRollups` without opening `history.db` or an archive; a trap file/permission test proves this boundary.
  - **c4:** The isolated-handle benchmark in `tools/tillr/telemetry/bench_test.go` remains the default evidence for [`OQ-TS1`](./tiered-storage-and-event-compaction.md#OQ-TS1); targeted reader tests, `just format`, and `just pack-sync` pass.
- **Verify:** `go -C tools/tillr test ./telemetry -run 'Test.*Read' -bench '^BenchmarkReadHandleVsAttach$' -benchtime=1x && go -C tools/tillr test ./watch -run 'Test.*Telemetry' && go -C tools/tillr-view test . -run 'Test.*(CPU|ControlRoom|Telemetry|Throughput)' && go -C tools/tillr-trace test . -run 'Test.*CPU' && go run -C tools/tillr ./cmd/pack-sync-check`

### Task ts-r4: Build the hot payload-blob substrate and transparent store readers

Implement [Section 4.3](./tiered-storage-and-event-compaction.md#43-payload-compression-and-deduplication) without enrolling any event kind. Bump `tools/tillr/store.SchemaVersion` from `9` to `10`; add `events.payload_sha256`, `payload_blobs`, and `idx_events_payload_sha256` through `event.EventsDDL`, `store.RegisterColumn`, and `store.RegisterPostColumnDDL` so fresh and version-9 stores both migrate in the required DDL order. Include `postColumnMigrations()` in `schemaDigest()` (and its cache invalidation) in `tools/tillr/store/open.go`, and validate the post-DDL definitions inside `migrate()` via `pragma_table_info`, `sqlite_master`, and `pragma_index_info` so malformed pre-existing tables, columns, or indexes that keep the expected names are refused rather than silently adopted by `IF NOT EXISTS`.

Add `github.com/klauspost/compress/zstd` to `tools/tillr/go.mod` (updating dependent `go.mod`/`go.sum` files as needed). Add `event.AppendWithThreshold`, canonicalize compact JSON with sorted keys and exact numeric tokens (`UseNumber()`), SHA-256 the canonical bytes, choose zstd only when it is strictly smaller, and store the inline payload as exactly `'{}'` for blob-backed rows. Add the explicit, initially empty, idempotent `event.RegisterBlobEligible` / `event.IsBlobEligible` registry.

Keep `tools/tillr/store` decoupled from `tools/tillr/settings` (do not guess `.tillr.toml` from store file paths). Expose `store.WithPayloadCompressThreshold(bytes int64) OpenOption` and `store.SetPayloadCompressThreshold(path string, bytes int64) (func(), error)` with precedence: explicit handle option, else per-canonical-path registered default, else `event.DefaultPayloadCompressThresholdBytes` (`1024`). Apply the caller's threshold option onto each leased `*Store` in `openSharedWritable` (`tools/tillr/store/share.go`) without changing `shareKey`, so shared single-writer pooling stays intact and earlier openers never shadow later overrides. Wire `settings.Storage.PayloadCompressThresholdBytes` (when `> 0`, preserving the `1024` default on zero-valued test configs) in `tools/tillr-drain`: register it at `(*Loop).Run` startup with `defer restore()`, copy `l.cfg.PostLanding.Storage = next.Storage` and update the registered threshold in `(*Loop).reloadSettingsOnLanding` (`tools/tillr-drain/drain/settings_reload.go`), and pass `store.WithPayloadCompressThreshold` in `onceFace` (`tools/tillr-drain/main.go`), adding no field or mutex to `struct Loop`.

Resolve payloads in `store.Reader` (`Events`, `EventsSelected`, `EventsOfKind`, `EventsForObjects` preserving its 400-object batching, and `ReadSnapshot` via `events`, `selectedEvents`, and `queryEvents`), event caches (`sameEvent` in `tools/tillr/store/eventcache.go`, shared by `narrowcache.go`), and all six payload queries in `tools/tillr/watch/tillr_source.go` (`ReadWindow`, all three queries in `syncKinds` including the batched cache-tail manual row scan calling `decodeTillrObservationPayload`, `loadActiveSeedEvents`, and `deriveRule`) with a single-query `LEFT JOIN` per query/batch. Return corruption errors naming the event sequence and SHA-256 digest for missing blobs, unknown codecs, bad zstd, or length mismatch. Keep unmigrated kind readers and raw SQL behavior unchanged until `ts-r4b`.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** A fresh store and an independently created SchemaVersion-9 fixture migrate to schema 10 with `payload_blobs`, nullable `events.payload_sha256`, and `idx_events_payload_sha256`, with `postColumnMigrations()` included in `schemaDigest()`; `migrate()` refuses partial or malformed definitions — including wrong column types, missing `NOT NULL`, missing `sha256` primary key, extra `payload_blobs` columns, non-nullable `events.payload_sha256`, or a `UNIQUE`/wrong-column/non-partial `idx_events_payload_sha256` that retains the expected name — with a clear error and is idempotent.
  - **c2:** Canonicalization is deterministic across object insertion order, preserves integers above `2^53`, deduplicates identical canonical bytes, selects raw storage when zstd is not smaller, and writes `'{}'` only with a non-NULL digest; below-threshold and unregistered kinds remain inline.
  - **c3:** `store.Reader` (`Events`, `EventsSelected`, `EventsOfKind`, `EventsForObjects`), `ReadSnapshot`, event caches including `sameEvent`, and all six payload queries in `tools/tillr/watch/tillr_source.go` resolve blob payloads transparently with no per-row N+1 lookup; injected missing/corrupt/wrong-length blobs fail loudly and name sequence plus SHA-256.
  - **c4:** `store.WithPayloadCompressThreshold` (preserved per lease in `openSharedWritable` without splitting `shareKey`) and `store.SetPayloadCompressThreshold` reach `(*Tx).Append` in precedence order, and `tools/tillr-drain` wires `settings.Storage.PayloadCompressThresholdBytes` on `(*Loop).Run`, `(*Loop).reloadSettingsOnLanding`, and `onceFace` with no new `struct Loop` field or mutex; tests prove both a non-default `settings.Storage` threshold and a per-handle shared-pool override change the offload decision for a test-only eligible kind while zero production kinds are opted in, and `TestArchitecture`, `just format`, and `just pack-sync` pass.
- **Verify:** `go -C tools/tillr test ./event ./store -run 'Test.*(Payload|Blob|Canonical|Schema|Migrate|Event|Cache)' && go -C tools/tillr test ./watch -run 'Test.*(Payload|Blob|Event)' && go -C tools/tillr-drain test ./drain -run 'Test.*(Payload|Threshold|SettingsReload)' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`

### Task ts-r4b: Audit and enroll only blob-safe event kinds

Starting only after `ts-r5`, inventory every production raw `SELECT`, `json_extract(payload, ...)` expression index, and Go event decode for each proposed large-payload kind. Migrate every reader of an enrolled kind to the shared resolver before registering it, and ensure every non-drain producer binary that writes the kind wires its loaded `settings.Storage.PayloadCompressThresholdBytes` via `store.WithPayloadCompressThreshold` or `store.SetPayloadCompressThreshold`. Suitable initial candidates are large repeated kinds owned by the event producers (for example worker briefs, input/gate-plan snapshots, or request/alert bundles only when the audit proves all readers safe); no candidate is made eligible merely because it is usually large.

Keep the allowlist explicit and testable. Add a conformance gate that fails when a blob-eligible kind gains a production raw-SQL or expression-index dependency on inline `payload`, and ensure cold-archive streaming reuses the same resolver so archived lines never contain only `'{}'`. Leave every kind whose reader audit is incomplete inline.

- **After:** ts-r5
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** For every enrolled kind, the audit covers production writers, `store.Reader` callers, direct event-table SQL, SQLite expression indexes, watch readers, and the `ts-r5` cold-archive export path; the registration is rejected when a kind name is empty or unknown.
  - **c2:** Enrolled kinds offload at threshold while non-enrolled kinds stay inline, and an active production query for every enrolled kind returns the same decoded value from inline and blob-backed rows.
  - **c3:** A repository check inventories inline `payload` SQL for registered kinds and has positive controls that fail on a new unsafe `json_extract` / raw projection. The check itself must not rely on a stale hand-count in documentation.
  - **c4:** Existing behavior for all non-enrolled kinds is unchanged; targeted producer/consumer suites, the new audit check, `just format`, and `just pack-sync` pass.
- **Verify:** `go -C tools/tillr test ./event ./store -run 'Test.*(BlobEligible|PayloadReader|PayloadAudit)' && go -C tools/tillr-gate test . -run 'Test.*(Blob|Payload|Inline)' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`

### Task ts-r5: Add the cold-history schema, pure summaries, and immutable archive format

Create a shared cold-storage package in `tools/tillr` (owned by `tillr`, importable by drain, store, item/view, and trace code) that opens `history.db` and `.tillr/archive/` without coupling them to `state.db`. Define `terminal_item_summaries`, `settled_alert_summaries`, `historical_landings`, and `compaction_batches` with `summary_schema_version`, deterministic archive references, and the committed/evicted batch states required by [Section 5.2](./tiered-storage-and-event-compaction.md#52-crash-safe-compaction-and-tier-handoff-protocol).

Implement pure `BuildTerminalSummary` and `BuildSettledAlertSummary` functions over explicit item/alert/run/event snapshots and deterministic JSON encoding. Implement streaming zstd batch archives, SHA-256 byte digests, `.writing` temp files, `fsync`, atomic rename, and an indexed archive reference. A missing archive does not invalidate readable summaries. Use the `ts-r4` resolver for event payloads so blob-backed events enter the archive at full fidelity, and define the `settled_alert_summaries` write contract consumed by `ts-r6`.

- **After:** ts-r4
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Repeated calls to `BuildTerminalSummary` and `BuildSettledAlertSummary` with equal snapshots produce byte-identical summaries, including for terminal items identity/lineage, terminal outcome, execution/cost, verification/criteria, event range, archive reference, and `summary_schema_version`, and for alerts episode identity, settlement outcome, linked items, escalation history, event range, archive reference, and schema version.
  - **c2:** `history.db` schemas are created additively and independently of `state.db`; a read-only open of an absent history DB returns an empty view and creates no file. Batch receipt writes are idempotent by deterministic `batch_id`.
  - **c3:** Archive creation writes a zstd `.writing` file, includes full resolved event payloads and blob data, `fsync`s, computes the digest, renames atomically, and leaves no final file on encode/write failure. A digest mismatch is reported by verification without hiding valid summaries.
  - **c4:** Pure-function, archive round-trip, interruption, and schema tests pass; reuse the `github.com/klauspost/compress/zstd` dependency added in `ts-r4`, and include `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr test ./history -run 'Test.*(TerminalSummary|SettledAlertSummary|Archive|Schema|Batch|Corrupt|Missing)' && go run -C tools/tillr ./cmd/pack-sync-check`

### Task ts-r6: Replace delete-first compaction with the five-phase semantic handoff and drain upkeep

Use the `ts-r5` substrate to implement one shared compaction engine invoked by both `tillr-drain` upkeep and `tillr-store compact`. Under a non-blocking `.tillr/compact.lock`, select at most 200 eligible terminal items after the configured grace window and no live leases/open holds, with landed-item green-ref containment enforced, plus settled alert episodes eligible by their established settlement/grace boundary. Implement the five ordered phases exactly: plan; seal archive; commit idempotent terminal and settled-alert summaries, landing indexes, and batch receipt; evict hot rows in transactions of at most 500 rows; finalize and incremental-vacuum up to 200 pages.

Make Phase 4 copy/verify/commit ordered: no event or terminal auxiliary row is evicted before the `history.db` committed receipt and archive verification exist. Preserve the global `MAX(seq)` anchor. Prune each evicted chunk's orphaned `payload_blobs` only by indexed digest probes. Resume a `committed` batch on restart, sweep orphaned blobs, and never reconstruct or delete through a cross-database write transaction. Restore append-only triggers on every exit.

Replace `housekeepingEventKinds` and the old gzip delete-only `compact` path; `--telemetry-only` retains the Tier-2 engine, while ordinary `compact` uses semantic compaction. Wire size/WAL/terminal-settlement triggers into drain upkeep with bounded batches and writer yielding. Record `drain.compaction-error` without failing the loop; a held lock is a clean no-op.

- **After:** ts-r4, ts-r5
- **Seat:** tricky
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Item selection enforces terminal state, grace age, no live run/lease/open hold, and landed green containment; alert selection includes only settled episodes beyond the same eligible settlement/grace boundary, with no linked unsettled work. One pass handles at most 200 terminal items plus their associated settled alerts, and an empty store exits O(1) without creating an archive.
  - **c2:** The Phase 2–3 barrier is crash-tested: failures before the history commit leave hot data intact; failures after commit resume Phase 4; failures during eviction remove no referenced blobs and never consume the global sequence anchor. The batch is idempotent across retries, and its committed receipts cover both terminal-item and settled-alert summaries.
  - **c3:** Eviction uses transactions of at most 500 rows, yields to waiting hot writers, prunes unreferenced blob digests with `idx_events_payload_sha256`, restores append-only protection, and performs only incremental rather than live full vacuuming.
  - **c4:** `tillr-store compact` and drain automatic upkeep call the same engine; lock contention is a no-op and I/O/SQLite errors produce a non-fatal diagnostic. Existing telemetry-only behavior remains available and tests cover size, WAL, and settled-item triggers.
  - **c5:** Crash/recovery, archive-before-eviction, shared-blob, append-only, terminal-item, settled-alert handoff, and upkeep tests plus `TestArchitecture`, `just format`, and `just pack-sync` pass. The settled-alert test proves the cold read facade can return the compacted alert from `history.db` with its linked item/episode metadata after hot eviction.
- **Verify:** `go -C tools/tillr test ./history -run 'Test.*(Compact|Compaction|Recovery|Batch|PayloadBlob|SettledAlert)' && go -C tools/tillr-store test . -run 'Test.*(Compact|Semantic|TelemetryOnly|Migration|Crash)' && go -C tools/tillr-drain test ./internal/upkeep -run 'Test.*(Compact|Compaction|Evict|Trigger|Failure|SettledAlert)' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`

### Task ts-r7: Add explicit cold-history read faces and archive archaeology

Add a shared read facade over `history.db` that unions active hot records with terminal summaries only when the caller explicitly includes history. Add `--include-history` to the item list/show surfaces, an Observatory Archive/Item Story endpoint, and `tillr-trace` forensic history lookup. Default Pulse, Queue, Running, watch evaluation, drain planning, and landing reads remain hot-only and never open cold storage.

Implement deterministic summary queries for historical items, settled alerts, and historical landings, plus explicit archive unpack only for archaeology. Resolve full event payloads through the same blob resolver used at ingestion/compaction. Replace the old archive-grep behavior with keyed, bounded reads; the archive endpoint reports a missing/corrupt bundle as an archive error while retaining a readable summary response where possible. Add `rebuild-history` here as a verifier-controlled maintenance face that regenerates summaries from retained immutable bundles without writing or restoring events into `state.db`.

- **After:** ts-r5, ts-r6
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Hot item/watch/drain/view faces do not open `history.db` or archive files by default. A focused permission/trap test fails if a live face crosses that boundary.
  - **c2:** `tillr item list/show --include-history`, Observatory Archive/Item Story, and trace history return active plus historical records with stable IDs and terminal ordering; pagination is bounded and an absent cold DB returns no historical rows without creating files.
  - **c3:** Archive archaeology verifies its digest/index, streams resolved full payloads, and reports missing or corrupt archives explicitly without suppressing valid `history.db` summaries. `rebuild-history` is resumable, idempotent, and never writes `state.db`.
  - **c4:** Targeted CLI/view/trace/history tests, `just format`, and `just pack-sync` pass; no `ATTACH DATABASE` write or implicit archive unpack appears on a hot path.
- **Verify:** `go -C tools/tillr-item test ./item -run 'Test.*(IncludeHistory|History|Cold)' && go -C tools/tillr test ./history -run 'Test.*(ReadHistory|Archive|Rebuild)' && go -C tools/tillr-view test . -run 'Test.*(History|Archive|ItemStory|HotBoundary)' && go -C tools/tillr-trace test . -run 'Test.*(History|Archive)' && go run -C tools/tillr ./cmd/pack-sync-check`

### Task ts-r8: Add resumable tier migration, archive verification, and tier-aware status

Add `tillr-store migrate-tiers --store .tillr/state.db` as the zero-downtime cutover for existing stores. Stage 1 creates `telemetry.db` and routes new samples through `ts-r2`; Stage 2 resumes legacy telemetry backfill plus terminal-item semantic compaction in bounded checkpoints, reusing the `ts-r6` engine rather than duplicating archive or eviction logic. Every batch is recorded idempotently so a process kill can resume without changing already-migrated data.

Add `tillr-store verify-archive` to check every indexed bundle's file, range, and SHA-256, and report summary-only damage safely. Add or extend `tillr-store status` (without changing the unrelated repository `inventory` face) to report file/WAL bytes, active versus compacted counts, telemetry raw/rollup counts, history summary counts, archive verification state, fragmentation ratio, and explicit `state.db < 50 MB` / `state.db-wal < 8 MB` target comparisons. Read-only status creates no missing tier.

Document the optional maintenance pause for a final `compact --vacuum` only after the online migration has left the hot working set; reject full vacuum as an automatic live-loop action. Update store help and operator docs to name the resumable phases and recovery commands.

- **After:** ts-r2, ts-r3, ts-r4, ts-r4b, ts-r5, ts-r6, ts-r7
- **Seat:** tricky
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `migrate-tiers` backfills legacy `D-TS6` telemetry into rollups and evicts those hot rows in bounded 5,000-row chunks; it compacts eligible terminal items only through the same 200-item semantic batch engine, recording enough progress to resume after interruption at any phase.
  - **c2:** New telemetry continues during migration without a state-to-telemetry cross-DB transaction, no terminal history is lost on failure, the global event anchor survives, and rerunning a completed migration is an idempotent no-op.
  - **c3:** `verify-archive` detects missing, truncated, digest-mismatched, and index-range-mismatched bundles while leaving summary readability clear; `rebuild-history` remains available for a schema-version rebuild from verified archives.
  - **c4:** `status` reports all three tiers' file/WAL sizes and row groups, active/compacted counts, fragmentation, and target comparisons without creating absent read-only stores. A full vacuum is exposed only as an explicit maintenance command, never automatic upkeep.
  - **c5:** Kill/resume migration, absent-tier status, archive corruption, and no-history-loss fixtures pass with `just format` and `just pack-sync`; store help and operator docs match the implemented faces.
- **Verify:** `go -C tools/tillr-store test . -run 'Test.*(MigrateTiers|VerifyArchive|Status|Tier|Resume|ArchiveCorrupt)' && go -C tools/tillr test ./history -run 'Test.*(Verify|Rebuild|Migration)' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check && uvx vantage-check docs/design/tiered-storage-and-event-compaction-plan.md`

## Completion shape

The design is complete when all eight replacement tasks are landed in dependency order: Tier-2 writer and reader boundaries are exact, large payloads are deduplicated only behind audited per-kind opt-ins, terminal history is represented by verified summaries plus immutable archives, five-phase compaction and crash recovery are shared by drain and operator tooling, hot read faces never cross into cold storage, and existing stores can be migrated resumably with observable tier status. The observable targets remain the design's `state.db < 50 MB`, `state.db-wal < 8 MB`, complete history, and zero telemetry/archival `SQLITE_BUSY` attribution to the hot operational lock.
