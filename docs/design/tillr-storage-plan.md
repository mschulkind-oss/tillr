---
title: "The item graph's record is a log per item, written by one process — implementation plan"
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - tillr-storage.md
summary: "Companion implementation plan for docs/design/tillr-storage.md. Tasks t1 to t4 (shared per-path store handles, read-phase plan input gathering, the narrow graphstore package and conformance suite, and the repository storage trial harness recording Trials 1 to 6 in docs/reference/tillr-storage-trials.md) have landed (52213689, ba0854e6, eda4a3df, 984a6b76), with t3 retired from active dispatch via designer reconciliation; tasks t5 to t7 remain held on OQ-TS1 (now open for owner ruling) and OQ-TS3 (blocked on OQ-TS1)."
---

# The item graph's record is a log per item, written by one process — implementation plan

**Design:** [`tillr-storage.md`](./tillr-storage.md)
**Design stamped at:** `d549e099e97c5dd0fa1d77a8c0e24e46b8d404fa`
**Tree surveyed at:** `a9baa665beb7` (2026-12-20; originally surveyed at `4e08b1eb81f5` on 2026-12-03)

The task cuts, package boundaries, cancellation reconciliation, and engineering mechanisms below implement the designer's decisions [`D-TS1`](./tillr-storage.md#D-TS1) to [`D-TS11`](./tillr-storage.md#D-TS11) and [`OQ-TS2`](./tillr-storage.md#OQ-TS2) in [`tillr-storage.md`](./tillr-storage.md) (**not** owner rulings; the owner may overturn any of them). Tasks `t1` through `t4` have landed on `main` (`t3` is retired from active dispatch under [`D-TS11`](./tillr-storage.md#D-TS11) so it does not re-queue a no-op build); [`OQ-TS1`](./tillr-storage.md#OQ-TS1) is now open for the owner's ruling using [`tillr-storage-trials.md`](../reference/tillr-storage-trials.md), and [`OQ-TS3`](./tillr-storage.md#OQ-TS3) remains blocked on [`OQ-TS1`](./tillr-storage.md#OQ-TS1).

## Ground truth on `HEAD` (`145af3e43e19`)

1. **Built from [Section 9.1](./tillr-storage.md#91-what-is-fixed-first-whatever-is-ruled) (all four S1 usage faults):**
   - **Landing ref move outside `WriteTx`:** `publishLanding`, `claimLanding`, and `recordPublished` in [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go), verified by `TestFinalMoveHoldsNoStoreWriteAndTheClaimRefusesClose` and `TestGitPreparationAllowsHeartbeatAndClose` in [`tools/tillr-land/contention_test.go`](../../tools/tillr-land/contention_test.go).
   - **High-frequency unread event kind (`c0aeaa95`):** `run.child-session` writes in [`tools/tillr-run/run/progress.go`](../../tools/tillr-run/run/progress.go) emit only on child start and completion (`progress_internal_test.go`).
   - **Shared per-path store handles (`t1`, `52213689`):** `tools/tillr/store` shares one reference-counted writable `*sql.DB` (plus sidecar) and one read `*sql.DB` pool per canonical store path while held open, and `(*Loop).Run` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) holds a process-lifetime lease.
   - **Read-phase plan input gathering and `store.CheckIO` (`t2`, `ba0854e6`):** `(*Loop).applyPlanRecorded` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) pre-gathers Git and file inputs via `GatheringFor` + `writeGatheredFrom`, and `runhistory.Gather` in [`tools/tillr-drain/internal/runhistory/gathered.go`](../../tools/tillr-drain/internal/runhistory/gathered.go) enforces `store.CheckIO`.
2. **Built from S2 and Trials (`t3`, `t4`):**
   - **`tools/tillr/graphstore` (`t3`, `eda4a3df`):** implements the narrow `Store` interface of [Section 6](./tillr-storage.md#6-the-interface-the-rest-of-tillr-sees), pure fog-of-war refusal checks ([`tillr-graph-is-the-path.md` §4.3](./tillr-graph-is-the-path.md#43-what-the-store-refuses)), `request_id` deduplication, SQLite implementation over `tools/tillr/store`, and reusable `storetest` conformance tests ([`OQ-TS2`](./tillr-storage.md#OQ-TS2)). Steps 3–4 already landed the shadow projection (`recordGraphEnding` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) writes through `graphwire.Writer` while retaining the legacy `node_endings` write), and the remaining graph-driven fog-node dispatcher cutover belongs to Step 9 of [`tillr-graph-is-the-path.md` §13](./tillr-graph-is-the-path.md#13-migration-order).
   - **Repository storage trial harness and report (`t4`, `984a6b76`, graduated in `60b476c4`):** `tools/tillr-store/trials` (`tillr store trials`) ran Trials 1 to 6 on a verified healthy btrfs file system on 2026-11-30 with zero violations and recorded the measurements in [`tillr-storage-trials.md`](../reference/tillr-storage-trials.md) (`CURRENT`, verified at `fe64192683ca`).
3. **Held tasks (`t5` to `t7`):**
   - `t5` (S3 single writer over SQLite) and `t6` (S4 per-item logs) wait on [`OQ-TS1`](./tillr-storage.md#OQ-TS1); `t7` (stuck-writer action) waits on [`OQ-TS3`](./tillr-storage.md#OQ-TS3). If [`OQ-TS1`](./tillr-storage.md#OQ-TS1) selects Option A (stop at S2), `t5` to `t7` and [`OQ-TS3`](./tillr-storage.md#OQ-TS3) are retired.

## Standing architecture and mirror rules

- **Drain architecture (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Every task touching `tools/tillr-drain` must run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before finishing. `drainAllowlist` freezes the `.go` filenames in `tools/tillr-drain/drain/` (add no new non-test domain `.go` file there; place new domain packages under `tools/tillr-drain/internal/<pkg>` with a valid `// tillr-arch: layer=<N> imports=<csv>` `doc.go`), `*_bridge.go` and `*_aliases.go` wrappers stay at most 10 lines, and `struct Loop` (`maxLoopFields = 159`, `maxLoopMutexes = 26`) is at its ceiling — add zero fields or mutexes to `struct Loop` (hold process-scoped store pooling inside `tools/tillr/store` or `bgactors.State`).
- **No Python (`tools/gate/checks/no-python.json`):** All trial harnesses, cursor readers, and utilities are written in Go.
- **Formatting and pack mirror:** For every task touching `tools/tillr*`, stage new files first, run `just format`, then run `just pack-sync` and include the derived mirror under `yolo-packs/tillr/files/local/share/tillr/` in the same commit.
- **No subprocess `uvx` under `go test`:** Any test exercising sync or question state must inject a stub `QuestionsCmd` or `vantage.ParseIndex`.

## Tasks

### Task t1: Share one reference-counted store handle per canonical path in each process

**Landed in `52213689`:** process-scoped handle sharing is already implemented on `main` (`S1` in [`tillr-storage.md` §9.1](./tillr-storage.md#91-what-is-fixed-first-whatever-is-ruled)). In [`tools/tillr/store/share.go`](../../tools/tillr/store/share.go), non-owner, non-private `store.Open`, `store.OpenMigrated`, and `store.OpenRead` calls (with `preserveJournalMode == false` for writable opens and empty URI `params` for read opens) reuse one underlying writable `*sql.DB` (plus sidecar) per `shareKey` (`path`: `canonicalPath(path)`, `busy`: `cfg.busyTimeout`) and one read `*sql.DB` pool per `shareKey` (`path`: `canonicalPath(path)`, `read`: `true`, `busy`: `cfg.busyTimeout`, `readConns`: `cfg.readConns`) while a handle is open for the same file identity (`os.SameFile`) and — for migrating writable opens — an unchanged `schemaDigest()`. When the file identity at the path changes (or when a migrating writable open sees a different `schemaDigest()`), `openSharedWritable` / `openSharedRead` opens separate connections owned by that handle. When the last lease closes (`refs == 0`), the underlying connections close cleanly (so sequential `NewLoop` restarts and `t.TempDir()` cleanup in `go test` close cleanly) while keeping `CheckpointOwner`'s dedicated keeper handle compatible with [`store-checkpoint-restart.md`](../reference/store-checkpoint-restart.md). At the top of `(*Loop).Run` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), the loop calls `store.Lease(ctx, l.cfg.Store)` and defers `release()` when `leaseErr == nil` (proceeding without a run-lifetime lease if `store.Lease` returns an error, and likewise calling `store.OpenRead(ctx, l.cfg.Store)` and deferring `rs.Close()` when `rerr == nil`), with zero new fields or mutexes on `struct Loop` so `TestArchitecture` stays green. If this task is dispatched against a trunk containing `52213689` and all four criteria and verification checks already pass on the unmodified tree, verify them and settle as `no_change` without making a synthetic edit.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./store/... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestSharedStoreHandle|TestCheckpoint|TestRestart'`
- **Criteria:**
  - **c1:** `tools/tillr/store` ([`tools/tillr/store/share.go`](../../tools/tillr/store/share.go): `shareKey`, `openSharedWritable`, `openSharedRead`) shares one underlying writable `*sql.DB` (and sidecar) per `shareKey` (`canonicalPath(path)`, `busy` = `cfg.busyTimeout`) and one underlying read `*sql.DB` pool per `shareKey` (`canonicalPath(path)`, `read: true`, `busy` = `cfg.busyTimeout`, `readConns` = `cfg.readConns`) across concurrent non-owner, non-private `Open`, `OpenMigrated`, and `OpenRead` calls (with `preserveJournalMode == false` for writable opens and empty URI `params` for read opens) while an entry is live for the same file identity (`os.SameFile`) and — for migrating writable opens — an unchanged `schemaDigest()` (opening separate connections when file identity changes or a migrating writable open sees a different registered `schemaDigest()`), running schema migration at most once per live shared entry for a given schema digest and closing underlying descriptors when `refs` reaches zero.
  - **c2:** `tools/tillr/store` (`WritableOpens` and `SecondWriterOpens`, backed by `countWriterOpen` in `tools/tillr/store/share.go`) tracks non-owner, non-private writable pool opens per canonical path so tests detect and fail if a second concurrent non-owner, non-private writable `*sql.DB` opens on the same canonical store path while one is already live.
  - **c3:** `(*Loop).Run` in `tools/tillr-drain/drain/loop.go` calls `store.Lease(ctx, l.cfg.Store)` and defers `release()` when `leaseErr == nil` (proceeding without a run-lifetime lease if `store.Lease` returns an error; adding zero fields or mutexes to `struct Loop`), and `TestSharedStoreHandleLoopOpensOneWritablePoolAcrossPasses` in `tools/tillr-drain/drain/shared_store_handle_test.go` asserts `store.WritableOpens(f.store) - before <= 1` (`0` when `fixtureAt` in `tools/tillr-drain/drain/loop_test.go` already holds a live handle until `t.Cleanup`, or `1` when no prior handle is open) and `store.SecondWriterOpens() - secondBefore == 0` across a multi-pass run.
  - **c4:** Existing `tools/tillr/store` and targeted `tools/tillr-drain` restart/checkpoint tests pass with no change to stored schema, `TestArchitecture` passes, and `just pack-sync` is clean (or already clean on the unmodified base tree when settling as `no_change`).

### Task t2: Pre-gather plan inputs outside `WriteTx` and enforce `CheckIO` in `runhistory.Gather`

Eliminate `GatherMiss` write-lock rollbacks on the normal `applyPlanRecorded` path (`S1` in [`tillr-storage.md` §9.1](./tillr-storage.md#91-what-is-fixed-first-whatever-is-ruled)) across [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) and [`tools/tillr-drain/internal/runhistory/gathered.go`](../../tools/tillr-drain/internal/runhistory/gathered.go). Pre-populate `GatheringFor` in a read phase before entering `writeGatheredFrom` (matching [`tools/tillr-drain/drain/trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go)) so Git and file reads run before `BEGIN IMMEDIATE`, switch `runhistory.Gather` from observing `store.ReportIO` to enforcing `store.CheckIO`, and verify that state changes between the read phase and `WriteTx` recompute cleanly. Respect `TestArchitecture` (no new `.go` file in `drain/`, zero new fields on `struct Loop`) and run `just format` and `just pack-sync`.

- **After:** t1
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/runhistory/... && go -C tools/tillr-drain test ./drain -run 'TestWholeLog|TestApplyPlan|TestPlanApplication'`
- **Criteria:**
  - **c1:** `(*Loop).applyPlanRecorded` pre-gathers Git and file inputs via `GatheringFor` in a read transaction before calling `writeGatheredFrom`, so an unchanged store commits in one `WriteTx` with zero `GatherMiss` rollbacks and zero subprocess or filesystem gathers under `store.HoldsWrite()`.
  - **c2:** `runhistory.Gather` calls `store.CheckIO` rather than `store.ReportIO`, failing immediately if invoked on a goroutine holding a store write lock without a cached `Gathering` entry.
  - **c3:** A test mutates item or claim state between the read-phase gather and `writeGatheredFrom` and verifies that the stale plan application is refused or recomputed cleanly against the updated state without corrupting rows; `TestArchitecture` and `just pack-sync` pass.

### Task t3: Add `tools/tillr/graphstore` with the narrow Section 6 interface, pure fog checks, and SQLite implementation

Already implemented and verified on trunk at `a9baa665beb7` (landed in `eda4a3df`, `feat(graphstore): add the narrow item-graph Store interface, pure fog checks and SQLite backend with a conformance suite`): [`tools/tillr/graphstore/store.go`](../../tools/tillr/graphstore/store.go) defines the narrow `Store` interface for [`D-TS1`](./tillr-storage.md#D-TS1) and [`OQ-TS2`](./tillr-storage.md#OQ-TS2) ([`tillr-storage.md` §6](./tillr-storage.md#6-the-interface-the-rest-of-tillr-sees)), [`tools/tillr/graphstore/fog.go`](../../tools/tillr/graphstore/fog.go) implements staleness comparison and all ten pure fog-of-war refusals of [`tillr-graph-is-the-path.md` §4.3](./tillr-graph-is-the-path.md#43-what-the-store-refuses) (plus parallel-node claims under [`R-GP1`](./tillr-graph-is-the-path.md#decision-ledger)), [`tools/tillr/graphstore/sqlite.go`](../../tools/tillr/graphstore/sqlite.go) provides the SQLite `Store` implementation over `tools/tillr/store`, [`tools/tillr/graphstore/storetest/suite.go`](../../tools/tillr/graphstore/storetest/suite.go) exports the reusable `Store` conformance suite, and the pack mirror under `yolo-packs/tillr/files/local/share/tillr/tillr/graphstore/` is in sync. Steps 3–4 already landed the shadow projection (`recordGraphEnding` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) writes through `graphwire.Writer` while retaining the legacy `node_endings` write), and the remaining graph-driven fog-node dispatcher cutover belongs to Step 9 of [`tillr-graph-is-the-path.md` §13](./tillr-graph-is-the-path.md#13-migration-order). Retired from active dispatch via designer reconciliation in response to `conflict-run-item-tillr-storage-t3-a1-n1` so no no-op build is dispatched.

- **After:** none
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-storage.md#D-TS11` — designer's reconciliation on 2026-12-20 (not an owner ruling; the owner may overturn it): all three criteria (`c1`–`c3`) for [`D-TS1`](./tillr-storage.md#D-TS1) and [`OQ-TS2`](./tillr-storage.md#OQ-TS2) already landed on trunk in `eda4a3df`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./graphstore/...`
- **Criteria:**
  - **c1:** Satisfied on trunk (`eda4a3df`): `Store` in [`tools/tillr/graphstore/store.go`](../../tools/tillr/graphstore/store.go) defines all fourteen calls of [`tillr-storage.md` §6](./tillr-storage.md#6-the-interface-the-rest-of-tillr-sees) (`Transform`, `Claim`, `End`, `Note`, `CreateItem`, `ReviseItem`, `ChangeQueue`, `RecordFact`, `ReadItem`, `ListReadyNodes`, `ReadQueue`, `EventsSince`, `Head`, `WaitPast`; four additive queue-graph methods `TransformQueue`, `ClaimQueueNode`, `EndQueueNode`, and `NoteQueueNode` were later introduced in `f34973a6`), and `TestStoreInterfaceIsTheSectionSixCallsAndNothingWiderThanData` in [`tools/tillr/graphstore/interface_test.go`](../../tools/tillr/graphstore/interface_test.go) enforces that no method accepts a callback, SQL statement, or transaction handle.
  - **c2:** Satisfied on trunk (`eda4a3df`): `CheckStale`, `CheckTransform`, `CheckPremisesHeld`, `CheckFixedFields`, `CheckEdgeTargets`, `CheckDanglingInputs`, `CheckCycle`, `CheckReadOnlyParents`, `CheckDeclared`, `CheckClaim`, `CheckEnd`, and `CheckNote` in [`tools/tillr/graphstore/fog.go`](../../tools/tillr/graphstore/fog.go) implement staleness comparison, all ten refusals of [`tillr-graph-is-the-path.md` §4.3](./tillr-graph-is-the-path.md#43-what-the-store-refuses), and parallel-node claims under [`R-GP1`](./tillr-graph-is-the-path.md#decision-ledger) as pure functions tested directly in memory by `TestTheTenRefusals`, `TestStalenessComparison`, `TestClaimRefusals`, `TestParallelWritingNodesFollowThePlan`, `TestEndingRefusals`, and `TestPureChecksCreateNothingOnDisk` in [`tools/tillr/graphstore/fog_test.go`](../../tools/tillr/graphstore/fog_test.go) with no database or directory created.
  - **c3:** Satisfied on trunk (`eda4a3df`): `SQLite` and `OpenSQLite` in [`tools/tillr/graphstore/sqlite.go`](../../tools/tillr/graphstore/sqlite.go) and the exported conformance suite `storetest.Run` in [`tools/tillr/graphstore/storetest/suite.go`](../../tools/tillr/graphstore/storetest/suite.go) (exercised by `TestSQLiteConformance` in [`tools/tillr/graphstore/sqlite_test.go`](../../tools/tillr/graphstore/sqlite_test.go)) verify every Section 6 call, refusal recording without advancing item revision, single-winner concurrent `Claim`, `request_id` deduplication, and cursor replay (`EventsSince`, `Head`, `WaitPast`), and `yolo-packs/tillr/files/local/share/tillr/tillr/graphstore/` mirrors `tools/tillr/graphstore/`.

### Task t4: Build the repository storage trial harness (`tools/tillr-store/trials`) and record Trials 1 to 6

Build the repeatable trial harness and prototype structures in `tools/tillr-store/trials` (wired as `tillr store trials` in [`tools/tillr-store/`](../../tools/tillr-store/)) implementing [`tillr-storage.md` §10](./tillr-storage.md#10-trials-owed-before-building) behind `tools/tillr/graphstore`, run all six trials on a verified healthy file system, and commit the measured report at `docs/reference/tillr-storage-trials.md` so [`OQ-TS1`](./tillr-storage.md#OQ-TS1) and [`OQ-TS3`](./tillr-storage.md#OQ-TS3) have repository-backed evidence (leaving [`tillr-storage.md`](./tillr-storage.md) untouched so its plan stamp stays current). Update [`tools/tillr-store/README.md`](../../tools/tillr-store/README.md), run `uvx vantage-check docs/reference/tillr-storage-trials.md`, and run `just format` and `just pack-sync`.

- **After:** t1, t2, t3
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-store test ./trials/... && uvx vantage-check docs/reference/tillr-storage-trials.md && go -C tools/tillr run ./cmd/tillr-docs-check`
- **Criteria:**
  - **c1:** `tools/tillr-store/trials` implements structures `A` (multi-process SQLite with `t1` and `t2`), `B` (single writer daemon over SQLite `graphstore` via Unix domain socket and `flock`), and `L` (single writer daemon over `items/<id>.jsonl` and `queue.jsonl` with no flush on the write path, torn-tail cut, and `boot_id` gap cut), all passing `graphstore`'s conformance suite, and exposes one command (`tillr store trials`) that checks filesystem health before running and refuses to record results if filesystem errors occur.
  - **c2:** Trial 1 runs `A`, `B`, and `L` interleaved across multiple rounds through the burst workload, 20-way 1,000-node claim race, 50-round random `SIGKILL` recovery, throwaway test-store creation cost, and `L`/`B` writer startup at `1x`, `10x`, and `100x` item volume, asserting correctness invariants (zero double claims, zero lost acknowledged writes) with zero pass/fail assertions on elapsed time.
  - **c3:** Trials 2 to 6 run from the same harness: Trial 2 (`SIGSTOP`, blocked `write`, and in-check spin on the writer, verifying `flock` exclusion of a second writer and recording what clients observe), Trial 3 (all two-step cross-item and item-plus-queue acts of [`tillr-storage.md` §4.2](./tillr-storage.md#42-does-the-model-need-a-write-across-two-items) with writer kills between step 1 and step 2), Trial 4 (out-of-process Go CLI JSON cursor and item-log reader during the workload), Trial 5 (random tail cuts across logs with a changed simulated `boot_id`, verifying recovery to a prior consistent store sequence), and Trial 6 (cross-PID-namespace client/writer over a shared mount when `CLONE_NEWPID` is permitted, skipping namespace unshare cleanly when unprivileged while documenting the host-vs-container invocation).
  - **c4:** `docs/reference/tillr-storage-trials.md` records the exact commands run, filesystem health check, interleaved measurements, correctness counts, and date (with no scratch paths), [`tools/tillr-store/README.md`](../../tools/tillr-store/README.md) documents `tillr store trials`, and `vantage-check`, `tillr-docs-check`, and `just pack-sync` pass.

### Task t5: Run every `graphstore` write in one per-store writer process (`S3`)

If the owner's ruling on [`OQ-TS1`](./tillr-storage.md#OQ-TS1) selects `S3` (one writer over SQLite) or `S4` (one writer over per-item logs), promote the single-writer lifecycle (`D-TS2` in [`tillr-storage.md` §5.6](./tillr-storage.md#56-the-writers-life) and `S3` in [§9.2](./tillr-storage.md#92-the-order-against-the-graph-designs-sixteen-steps)) into production `tools/tillr/graphstore` and `tools/tillr-store`: auto-spawn a detached writer holding `<store>/writer.lock` (`flock`) listening on `<store>/writer.sock` (running in-process with no socket in tests, and refusing paths over the 107-byte Unix socket limit with a clear reason), keep SQLite as the record in `S3`, and wait with no time limit while reporting what the client is waiting on until [`OQ-TS3`](./tillr-storage.md#OQ-TS3) is ruled. Run `just format` and `just pack-sync`.

- **After:** t4
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-storage.md#OQ-TS1`](./tillr-storage.md#OQ-TS1) — decides whether tillr stops at S2 or builds a single writer process (S3 or S4) after the trials
- **Verify:** `go -C tools/tillr test ./graphstore/... && go -C tools/tillr-store test ./...`
- **Criteria:**
  - **c1:** While a writer process holds `<store>/writer.lock`, no other process opens the store for writing; 20 clients starting concurrently elect one writer and complete all requests with zero lock errors.
  - **c2:** Killing all writer and client processes with `SIGKILL` leaves no stale lock blocking the next client, which removes the dead socket under `flock`, starts a new writer, and applies writes with no manual repair.
  - **c3:** Clients waiting on the writer report what they are waiting on with no timeout failure, idle writers exit after the configured idle window (`60s` default), and test stores run the writer in-process without a socket; `just pack-sync` is clean.

### Task t6: Move item, queue, watch, and intake records to append-only logs and detach the SQLite view index (`S4`)

If the owner's ruling on [`OQ-TS1`](./tillr-storage.md#OQ-TS1) selects `S4` (the per-item log structure of [`tillr-storage.md` §5](./tillr-storage.md#5-the-recommended-structure), [§7](./tillr-storage.md#7-derived-data), and [§9.3](./tillr-storage.md#93-how-existing-state-is-carried-over)), implement the production log backend (`items/<item-id>.jsonl`, `queue.jsonl`, and [`D-TS10`](./tillr-storage.md#D-TS10)'s `watch.jsonl` and `intake.jsonl`, or a single store log if Trial 3 required the Section 8 fallback), migrate idle items one by one with live fold-comparison checks against the SQLite reference implementation, and move `state.db` to a detached rebuildable SQLite index read by `tillr-view` and CLI SQL readers while deleting `tools/tillr/store/checkpoint.go` from the write path. Run `just format` and `just pack-sync`.

- **After:** t5
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-storage.md#OQ-TS1`](./tillr-storage.md#OQ-TS1) — decides whether tillr adopts the append-only log store (S4) or stops at S2 or S3
- **Verify:** `go -C tools/tillr test ./graphstore/... ./store/... && go -C tools/tillr-store test ./... && go -C tools/tillr-view test ./...`
- **Criteria:**
  - **c1:** Every item's log reproduces its exact graph at every revision (verified against the SQLite `graphstore` implementation across all conformance fixtures), and all 69 tables of [`tillr-storage.md` §9.3](./tillr-storage.md#93-how-existing-state-is-carried-over) are accounted for across `items/<id>.jsonl`, `queue.jsonl`, `watch.jsonl`, `intake.jsonl`, and in-memory/index projections.
  - **c2:** Live migration moves only items with no claimed node, deletes and rewrites incomplete log moves after a crash, and halts further moves (without halting item execution) on any fold mismatch against SQLite.
  - **c3:** Deleting the derived SQLite index file loses zero state: rebuilding from the cursor reproduces identical query results, and `tillr-drain` completes passes with the indexer stopped and the index file absent.
  - **c4:** A non-tail damaged line in one item's log quarantines writes to that item alone (surfacing the item ID and line offset in `tillr store check` and `tillr-view`) while other items continue draining; `just pack-sync` is clean.

### Task t7: Enforce the ruled stuck-writer policy on writer clients and `tillr store`

Implement the owner's ruling on [`OQ-TS3`](./tillr-storage.md#OQ-TS3) in `tools/tillr/graphstore` and `tools/tillr-store` once a single writer (`t5`) is built — either keeping unbounded client waits paired with stuck-writer diagnostics only, or implementing the ruled kill/replacement command and cross-namespace reporting behavior. Run `just format` and `just pack-sync`.

- **After:** t5
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-storage.md#OQ-TS3`](./tillr-storage.md#OQ-TS3) — decides whether a command may kill an unresponsive writer process or must wait and report only
- **Verify:** `go -C tools/tillr test ./graphstore/... && go -C tools/tillr-store test ./...`
- **Criteria:**
  - **c1:** Writer clients and `tillr store` implement the exact stuck-writer wait, diagnostic, and (if authorized) kill behavior ruled in [`OQ-TS3`](./tillr-storage.md#OQ-TS3), including clear reporting when the writer lives in another PID namespace (`EPERM` / unaddressable PID).
  - **c2:** Integration tests verify client behavior against `SIGSTOP`-stopped and blocked writers under the ruled policy, and `just pack-sync` is clean.
