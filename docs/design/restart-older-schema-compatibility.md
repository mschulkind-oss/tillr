---
title: "Admit supported older-schema stores for restart-control handoffs"
status: accepted
stage: DECIDED
date: 2026-12-24
tags: [tillr, drain, restart, store, schema, design]
summary: "Settles the schema-version boundary and non-migrating append-hook guard so a replacement tillr binary can request a restart and await the replacement's answer against a supported older-schema store without migrating out from under the running daemon."
---

# Admit supported older-schema stores for restart-control handoffs

**Status:** Decided 2026-12-24 against `3e0d0b1726743853c72504fe6b98282d169815da` to answer `conflict-run-item-request-88ac009793-a2-n1` on `item-request-88ac009793`. This document settles the contract and does not track build progress. The version range in `restart.checkSchemaVersion` landed in `dbf9d3f7`; the append-hook guard and the keeper's version range are the scope of [task s1 of the companion plan](./restart-older-schema-compatibility-plan.md#task-s1-guard-append-hooks-by-schema-version-and-admit-older-stores-in-the-keeper).

> **In short.** During a store schema bump, the installed replacement binary must be able to file a `drain.restart-request` and await the replacement daemon's `drain.restart-answer` while the older daemon still owns the unmigrated store. `restart.checkSchemaVersion` and `keep.recordOperatorStartRequest` admit versions `1` through `store.SchemaVersion` while still refusing `< 1` and `> store.SchemaVersion`, and `(*store.Tx).Append` skips current-schema projection append hooks when the store's recorded schema version is older than `store.SchemaVersion`.

---

## 1. Diagnosis on `3e0d0b17` and request audit

### Why `conflict-run-item-request-88ac009793-a2-n1` was raised

Reading the saved request against [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json) (`F1`–`F7`) finds **no flaw in the request words**: every named file and symbol exists on `3e0d0b1726743853c72504fe6b98282d169815da`, the work fits the `build` seat, and the requested behavior matches the upgrade handoff already described in [Store schema upgrades](../reference/tillr-restart.md#store-schema-upgrades) (`D-RT2`, `D-RT3`, `D-RT5`).

The raised conflict was an identical-repeat refusal caused by an unrelated base-tree contradiction outside this item's scope:

- [`tools/gate/checks/drain-architecture.json`](../../tools/gate/checks/drain-architecture.json) declares `"scope": "tree"`, `"tier": "heavy"`, and `"offer": true`, with `"reads"` covering `tools/tillr-drain/`. Because `isOfferCheck` in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) honors explicit `"offer": true`, pre-landing offer checks run `TestArchitecture` on changes under `tools/tillr-drain/`.
- On `3e0d0b1726743853c72504fe6b98282d169815da`, `TestArchitecture` fails on pre-existing code from `b56b8f21b53d2d6af0afae6c3fc969cffbf676ad`: [`tools/tillr-drain/internal/pendingprojection/projection.go`](../../tools/tillr-drain/internal/pendingprojection/projection.go) lacks `doc.go` with a `// tillr-arch` header, and [`tools/tillr-drain/internal/planner/doc.go`](../../tools/tillr-drain/internal/planner/doc.go) does not declare `pendingprojection` in its imports.
- Meanwhile, `gateCheckInventoryWithHeavy` in [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go) unmarshals only `{ID, Scope, Tier}` and ignores `"offer": true`, so `allHeavyPostMergeChecks` classified `drain-architecture` as a decoupled post-merge check and `RouteObstacle` in [`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go) returned a `no-op` refusal (after filing a best-effort heavy repair) instead of holding on the red offer check.

Fixing `pendingprojection/doc.go`, `planner/doc.go`, or `gateCheckInventoryWithHeavy` is **not** part of `item-request-88ac009793`.

### Verified restart-control gaps on `3e0d0b17`

Inspecting the live restart, keeper, and store packages on `3e0d0b1726743853c72504fe6b98282d169815da` (`store.SchemaVersion = 10` in [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go)) surfaces three concrete gaps that need an explicit design contract before building:

1. **Exact-equality refusal in shared restart control.** `FileRequest` in [`tools/tillr-drain/restart/restart.go`](../../tools/tillr-drain/restart/restart.go) intentionally opens the store without migration (`store.Open(ctx, storePath, false, opts...)`), then calls `checkSchemaVersion`, which refuses both `version < store.SchemaVersion` and `version > store.SchemaVersion`. `readAnswer` (polled by `AwaitAnswer` for `--wait`) and `ReadAnswers` call the same `checkSchemaVersion`. Because `restartFace` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), `RequestRestart` in [`tools/tillr-drain/internal/mechanic/restart.go`](../../tools/tillr-drain/internal/mechanic/restart.go), and `restartFace` in [`tools/tillr-view/restart.go`](../../tools/tillr-view/restart.go) all delegate through `restart.File` / `restart.FileRequest` and `restart.AwaitAnswer`, none of them can request or wait on a restart against a pre-bump store.
2. **Duplicate older-schema refusal in keeper launch.** `recordOperatorStartRequest` in [`tools/tillr-drain/keep/keep.go`](../../tools/tillr-drain/keep/keep.go) carries its own `version < store.SchemaVersion` guard ahead of `restart.FileWithReason`, blocking the same handoff on keeper-driven restarts.
3. **Current-schema append hooks run on unmigrated older-schema stores.** `(*Tx).Append` in [`tools/tillr/store/write.go`](../../tools/tillr/store/write.go) executes every hook registered via `store.RegisterAppendHook` after `event.Append`. In `tillr-drain`, [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go) blank-imports `internal/pendingprojection`, whose `init()` registers `projectAppend` in [`tools/tillr-drain/internal/pendingprojection/projection.go`](../../tools/tillr-drain/internal/pendingprojection/projection.go). On a genuine pre-v10 store that lacks `active_item_work` and `active_item_pending_events`:
   - an ordinary `restart.File` appends `drain.restart-request` and causes `projectAppend` to write `meta.projection_head_seq` (a v10 projection key) into the unmigrated store; and
   - a mechanic restart (`mechanic.RequestRestart`) populates `Request.RunID` (`json:"run_id,omitempty"`), causing `itemForAppend` to resolve `payload["run_id"]` via `runs` (or query `active_item_pending_events`) and `projectAppend` to write `active_item_work`, failing with a SQLite `no such table` error on a real v9 store.

---

## 2. Restart-control schema-version boundary (`D-RSC1`)

*Designer decision from an operator request, 2026-12-24; not an owner ruling, and the owner may overturn it.*

### Relationship to the undecided general schema-compatibility policy

[Running a tree the pack has not rendered](../reference/tillr-distribution.md#running-a-tree-the-pack-has-not-rendered) notes that a general multi-version schema-compatibility policy is not decided because sharing one store across arbitrary versions trades loud refusals for quiet semantic mismatches. Admitting older schemas **only** for the restart-control protocol does not introduce general multi-version store sharing:

- [Store schema upgrades](../reference/tillr-restart.md#store-schema-upgrades) already requires the old loop to receive a restart request, run the replacement's `--check` preflight (`store.CheckMigration`), and exec into the replacement so the replacement commits the migration on startup.
- Restart requests (`drain.restart-request`) and answers (`drain.restart-answer`) read and append only the stable append-only `events` table (`event.Append` inserts `ts, kind, object_type, object_id, revision, payload`, unchanged across schema versions `1`–`10`).
- Regular read and write faces (`checkStoreSchemaVersion` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), covering faces such as `why`, `workers`, and `plan`) remain strictly equal to `store.SchemaVersion`.

### Exact version range and call sites

Match `loopCheckVersion` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go):

- **Admitted for restart control:** `1 <= version <= store.SchemaVersion`.
- **Refused:**
  - `version < 1` (unversioned or corrupt store; no migration marker recorded);
  - `version > store.SchemaVersion` (newer schema written by a newer binary than the caller).

Apply this range in both places that currently check schema equality before restart-control I/O:

1. **`checkSchemaVersion` in [`tools/tillr-drain/restart/restart.go`](../../tools/tillr-drain/restart/restart.go):** refuse `version < 1` and `version > store.SchemaVersion`, and admit `1 <= version <= store.SchemaVersion`. This single guard covers:
   - `FileRequest` (and its wrappers `File`, `FileWithOptions`, `FileWithReason`), serving `tillr-drain restart`, `mechanic.RequestRestart`, `keep.recordOperatorStartRequest`, `ActivateSchemaRoll` in [`tools/tillr-drain/internal/storelog/schema_roll.go`](../../tools/tillr-drain/internal/storelog/schema_roll.go), and `tillr-view restart`;
   - `readAnswer` (polled by `AwaitAnswer` for `--wait`), so a requester polling while the old daemon is still on version `N-1` continues polling without error across the handoff and observes the replacement's answer once the replacement migrates to version `N` and records `drain.restart-answer`; and
   - `ReadAnswers`.
2. **`recordOperatorStartRequest` in [`tools/tillr-drain/keep/keep.go`](../../tools/tillr-drain/keep/keep.go):** replace the local `version < store.SchemaVersion` refusal with `version < 1 || version > store.SchemaVersion` so keeper-initiated restart requests apply the same rule.

### Preserved migration safety and handoff safeguards

- **No migration on request or wait:** `FileRequest` continues opening with `store.Open(ctx, storePath, false, opts...)`; `readAnswer` and `ReadAnswers` continue opening with `store.OpenRead(ctx, storePath)`. Neither call path ever creates tables, runs `migrate`, or advances `schema_migrations`.
- **Preflight stays authoritative:** The running daemon still validates the replacement via `checkBinary` (`--check` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)), which calls `store.CheckMigration` whenever `checkVersion < store.SchemaVersion`. Any migration failure — including missing linked migration owners checked by `missingVersionOwners` in [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go) (currently target version `6`: `drain`/`workflow_selections` and `item`/`item_grants`) or a failing DDL/backfill step — answers `refused` and leaves the old daemon running and the store unmigrated.
- **Mechanic restart boundary:** `RequestRestart` in [`tools/tillr-drain/internal/mechanic/restart.go`](../../tools/tillr-drain/internal/mechanic/restart.go) already reads build and request history through `store.OpenRead` and files through `restart.FileRequest` with no independent schema-equality refusal; with `D-RSC1` and `D-RSC2` in place, mechanic restarts preserve all existing role, run-ID, duplicate-limit, and candidate-digest guards while working cleanly against supported older-schema stores.
- **Live-worker safeguards unchanged:** `Restarter.Settle`, `Restarter.Replace`, examination release, detached gate supervision, detached heavy-proof supervision, and worker lease preservation are untouched.

---

## 3. Non-migrating event-append hook guard (`D-RSC2`)

*Designer decision from an operator request, 2026-12-24; not an owner ruling, and the owner may overturn it.*

### Invariant

Registered `store.RegisterAppendHook` callbacks project newly appended events into **current-schema** (`store.SchemaVersion`) tables and metadata keys (today `pendingprojection.projectAppend` maintains `active_item_work`, `active_item_pending_events`, and `meta.projection_head_seq`). Running those hooks inside a write transaction against an unmigrated older-schema store either fails with missing-table SQLite errors (as when `mechanic.RequestRestart` appends a request carrying `payload["run_id"]` to a v9 store) or leaks newer-schema metadata (`meta.projection_head_seq`) into the older store.

Therefore, **`(*store.Tx).Append` in [`tools/tillr/store/write.go`](../../tools/tillr/store/write.go) must skip `appendHooks()` whenever the store's recorded schema version inside the transaction is strictly less than `store.SchemaVersion`.**

### Concrete mechanism

1. Track whether a `Store` handle is known to be at current schema (for example, `atCurrentSchema bool` on `Store` in [`tools/tillr/store/open.go`](../../tools/tillr/store/open.go), initialized to `true` when `open` ran with `migrate == true` and `false` when opened with `migrate == false`). Pass that state into `Tx` in `WriteTx`.
2. In `(*Tx).Append`, after `event.Append(t.ctx, t.tx, e)` succeeds, if `hooks := appendHooks(); len(hooks) > 0`:
   - When the handle is already known to be at current schema, run `hooks` with zero extra queries.
   - Otherwise, read the live schema version inside the same transaction (`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`, falling back to skipping hooks if `schema_migrations` is older than `store.SchemaVersion`).
   - If `version < SchemaVersion`, skip `hooks` and return `seq, nil` without mutating any current-schema projection tables or `meta` keys.
   - If `version >= SchemaVersion`, run `hooks` as before (a `Store` opened with `migrate == false` against an already-current v10 store, or a store migrated concurrently before this transaction began, still projects every appended event normally).
3. When the replacement daemon starts up and commits migration (`store.Open(..., true)` / `store.OpenMigrated`), registered table backfills (such as `store.RegisterTableBackfill("active-item-work", "active_item_work", Rebuild)` in [`tools/tillr-drain/internal/pendingprojection/projection.go`](../../tools/tillr-drain/internal/pendingprojection/projection.go)) rebuild the projection tables and `meta.projection_head_seq` from the full `events` log in the migration transaction, so no event appended prior to migration is lost.

This places the guard once in `tools/tillr/store` rather than patching individual projection hooks, so every future schema bump (`10 -> 11`, and beyond) inherits the same non-migrating append safety automatically.

---

## 4. Build scope, non-goals, and verification (`D-RSC3`)

*Designer decision from an operator request, 2026-12-24; not an owner ruling, and the owner may overturn it.*

### Files expected in the build change

- [`tools/tillr/store/open.go`](../../tools/tillr/store/open.go) and [`tools/tillr/store/write.go`](../../tools/tillr/store/write.go) (plus focused store test in `tools/tillr/store/`): non-migrating append-hook version guard (`D-RSC2`).
- [`tools/tillr-drain/restart/restart.go`](../../tools/tillr-drain/restart/restart.go) (plus focused restart tests in `tools/tillr-drain/restart/`): `checkSchemaVersion` range `1 <= version <= store.SchemaVersion` (`D-RSC1`).
- [`tools/tillr-drain/keep/keep.go`](../../tools/tillr-drain/keep/keep.go) (plus focused keeper test in `tools/tillr-drain/keep/`): `recordOperatorStartRequest` range aligned with `D-RSC1`.
- Shipped pack mirrors under `yolo-packs/tillr/files/local/share/tillr/` synced via `just pack-sync`.

### Explicit non-goals for `item-request-88ac009793`

- Do **not** change regular drain faces (`checkStoreSchemaVersion` for `why`, `workers`, `plan`, etc.) to accept older schemas.
- Do **not** bypass `loop --check` / `store.CheckMigration` or migrate during `FileRequest` / `AwaitAnswer`.
- Do **not** touch `tools/tillr-drain/internal/pendingprojection/doc.go`, `tools/tillr-drain/internal/planner/doc.go`, or `tools/tillr-drain/drain/obstacle_hold.go` inside this item; those belong to separate trunk/drain repairs.

### Required regression verification

A fixture that creates a v10 store and only deletes row `10` from `schema_migrations` still has `active_item_work` and `active_item_pending_events` present and therefore fails to exercise `D-RSC2`. Regression tests must use an **authentic pre-bump store fixture** — one whose `schema_migrations` maximum is `9` (or another supported `< store.SchemaVersion` version) **and** from which v10-only projection artifacts (`active_item_pending_events`, `active_item_work`, and `meta.projection_head_seq`) have been dropped:

1. **Ordinary request filing leaves schema and v10 tables/meta untouched:** `restart.File` / `FileRequest` succeeds against the authentic v9 fixture; `SchemaVersion()` stays `9`, `active_item_work` and `active_item_pending_events` remain absent, and `meta.projection_head_seq` is not created.
2. **Mechanic request filing against an authentic v9 fixture:** `mechanic.RequestRestart` (with a populated `MechanicRunID`, serialized as `payload["run_id"]`, and a matching `runs` row as well as an unmatched `run_id`) succeeds against the authentic v9 fixture without failing on missing v10 projection tables and leaves `SchemaVersion()` at `9`.
3. **Keeper start-request filing against an authentic v9 fixture:** `recordOperatorStartRequest` succeeds without refusing the supported older schema and leaves `SchemaVersion()` at `9`.
4. **`--wait` (`AwaitAnswer`) deterministically spans the handoff:** start `AwaitAnswer` while the store is still at v9, confirm at least one pre-migration poll succeeds (returns pending without schema error) before the replacement migrates the store to `store.SchemaVersion` and records `drain.restart-answer`, then confirm `AwaitAnswer` returns the replacement's `Answer` without error and without `time.Sleep` flakiness.
5. **Unsupported and newer schemas remain refused:** both `version == 0` (no migration rows) and `version == store.SchemaVersion + 1` fail in `FileRequest`, `readAnswer`/`AwaitAnswer`, `ReadAnswers`, and `recordOperatorStartRequest`.
6. **Migration preflight failure does not replace the daemon:** when `Restarter.Check` fails (including a failing `store.CheckMigration` preflight), `Restarter.Settle` records `AnswerRefused`, does not invoke replacement exec, and leaves the pre-bump store unmigrated.
7. **Store unit test for `D-RSC2`:** an append hook registered in `store` is skipped on `(*Tx).Append` against a store with `MAX(version) < SchemaVersion`, and runs normally on a store at `SchemaVersion` opened with either `Open(..., false)` or `Open(..., true)`.
8. **Pack sync:** `just pack-sync` produces a clean mirror with no drift in `pack-sync-test`.

---

<a id="decision-ledger"></a>

## 5. Decision ledger

| ID | Decision | Rationale |
| :--- | :--- | :--- |
| <a id="D-RSC1"></a>D-RSC1 | `restart.checkSchemaVersion` (`tools/tillr-drain/restart/restart.go`) and `keep.recordOperatorStartRequest` (`tools/tillr-drain/keep/keep.go`) admit store schema versions `1 <= version <= store.SchemaVersion` and refuse `< 1` and `> store.SchemaVersion`; regular faces (`checkStoreSchemaVersion`) stay strict (`version == store.SchemaVersion`) and migration validation stays in `loop --check` / `store.CheckMigration` *(designer decision from an operator request, 2026-12-24; not an owner ruling, and the owner may overturn it)* | Aligns restart-control filing and `--wait` polling with `loopCheckVersion` and [Store schema upgrades](../reference/tillr-restart.md#store-schema-upgrades) (`D-RT2`, `D-RT3`, `D-RT5`) without introducing general multi-version store sharing ([Running a tree the pack has not rendered](../reference/tillr-distribution.md#running-a-tree-the-pack-has-not-rendered)). |
| <a id="D-RSC2"></a>D-RSC2 | `(*store.Tx).Append` (`tools/tillr/store/write.go`) skips registered `appendHooks()` when the store's recorded schema version inside the transaction is `< store.SchemaVersion`, while still appending the event row via `event.Append`; stores already at `SchemaVersion` (whether opened with `create=false` or `create=true`) run append hooks normally, and replacement startup migration backfills projections via `store.RegisterTableBackfill` *(designer decision from an operator request, 2026-12-24; not an owner ruling, and the owner may overturn it)* | Prevents current-schema projection hooks (such as `pendingprojection.projectAppend`) from crashing on missing v10 tables during mechanic restarts (`payload["run_id"]`) or leaking `meta.projection_head_seq` into an unmigrated older store, and protects all future schema bumps structurally. |
| <a id="D-RSC3"></a>D-RSC3 | Regression tests for `item-request-88ac009793` must use an authentic pre-bump store fixture without newer-schema projection tables or metadata, covering ordinary `restart.File`, mechanic `RequestRestart` with `RunID`, `keep.recordOperatorStartRequest`, deterministic pre-to-post-migration `AwaitAnswer` polling, version `0` and `SchemaVersion + 1` refusals, failed migration preflight non-replacement, store append-hook gating, and `just pack-sync` *(designer decision from an operator request, 2026-12-24; not an owner ruling, and the owner may overturn it)* | A fixture that only rewinds `schema_migrations` retains v10 tables and masks the `pendingprojection.projectAppend` failure mode on real pre-bump stores. |
