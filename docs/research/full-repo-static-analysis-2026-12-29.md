# Full-Repository Static Analysis (2026-12-29)

Exhaustive static analysis across **16 disjoint shards**, reading **2,321 / 2,321** non-test source files (plus 4 extensionless pack and hook scripts), **0 skipped**.

---

## 1. Shard Coverage Summary

| # | Shard | Scope | Files Read | P0 | P1 | P2 | Missing |
|---:|---|---|---:|---:|---:|---:|---:|
| 1 | Drain Core A-L | `tools/tillr-drain/drain/` (`[0-9a-lA-L_]*`) | 89 / 89 | 4 | 12 | 12 | 3 |
| 2 | Drain Core M-Z | `tools/tillr-drain/drain/` (`[m-zM-Z]*`) | 110 / 110 | 5 | 10 | 11 | 3 |
| 3 | Drain Top & Subpkgs | `tools/tillr-drain/` (excl. `drain/`, `internal/`) | 156 / 156 | 1 | 12 | 23 | 10 |
| 4 | Drain Internal A-E | `tools/tillr-drain/internal/[a-eA-E]*` | 242 / 242 | 2 | 14 | 24 | 4 |
| 5 | Drain Internal F-L | `tools/tillr-drain/internal/[f-lF-L]*` | 143 / 143 | 2 | 10 | 12 | 6 |
| 6 | Drain Internal M-R | `tools/tillr-drain/internal/[m-rM-R]*` | 183 / 183 | 5 | 13 | 26 | 5 |
| 7 | Drain Internal S-Z | `tools/tillr-drain/internal/[s-zS-Z]*` | 124 / 124 | 0 | 11 | 13 | 3 |
| 8 | Core Tillr A-L | `tools/tillr/` root + `[a-lA-L]*` | 122 / 122 | 1 | 8 | 15 | 4 |
| 9 | Core Tillr M-Z | `tools/tillr/[m-zM-Z]*` | 169 / 169 | 5 | 26 | 15 | 6 |
| 10 | Tillr View | `tools/tillr-view/` (Go + React/TS) | 218 / 218 | 2 | 13 | 15 | 6 |
| 11 | Tillr Item | `tools/tillr-item/` | 132 / 132 | 6 | 8 | 20 | 9 |
| 12 | Tillr Run | `tools/tillr-run/` | 126 / 126 | 3 | 15 | 25 | 8 |
| 13 | Tillr Watch | `tools/tillr-watch/` | 98 / 98 | 0 | 10 | 5 | 4 |
| 14 | Tillr Gate | `tools/tillr-gate/` + `tools/gate/` | 199 / 199 | 3 | 13 | 14 | 6 |
| 15 | Land / Trace / Store / Bridge | `tools/tillr-{land,trace,store,bridge}/` | 103 / 103 | 3 | 16 | 16 | 6 |
| 16 | Statemap / CLI / Roll / Packs | `tools/{statemap,tillr-cli,tillr-roll,tillr-loop,observatory}`, `yolo-packs/`, `hooks/`, `bin/`, `config/` | 107 / 107 | 4 | 11 | 9 | 9 |
| **Total** | | | **2,321 / 2,321** | **46** | **202** | **254** | **92** |

---

## 2. P0 Critical Bugs

### `tools/tillr-drain/`

1. **Premature heavy-repair auto-resolution using pre-failure green proof** — [`fixer_resolve.go`](../../tools/tillr-drain/drain/fixer_resolve.go): `cancelStaleQueuedHeavyRepairs` resolves `greenSHA` (`refs/tillr/green`) and sets `greenNow = true` from `green-proof.json` at an older commit `A` without verifying that `proof.Commit` contains the failing commit `B` or that `proof.At[name]` postdates the failure, closing live `heavy-repair-*` items as `resolved-elsewhere`.
2. **Unsynchronized map reads on `l.activeItems` and `l.stageLaunch`** — [`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go): `hasActiveRunningLaneForEpisode` reads `l.activeItems[id]` and `l.stageLaunch.HasItem(id)` without holding `l.mu` while worker and settlement goroutines mutate them under `l.mu`.
3. **Unsynchronized map read on `result.spendCarried`** — [`loop.go`](../../tools/tillr-drain/drain/loop.go): `runContinuation` reads `result.spendCarried[record.RunID]` without `l.mu` while `countSettledSpend` writes it under `l.mu`.
4. **Unchecked slice-bounds panic on `d.RunRequest.Command[1:]`** — [`designer_compaction.go`](../../tools/tillr-drain/drain/designer_compaction.go): `ensureDesignerCompaction` slices `d.RunRequest.Command[1:]` before guarding `len(d.RunRequest.Command) > 0`.
5. **Unsynchronized concurrent map read/write on `l.staleBaseChecked`** — [`stale_base.go`](../../tools/tillr-drain/drain/stale_base.go) vs [`pass.go`](../../tools/tillr-drain/drain/pass.go): `pruneLoopState` deletes from `l.staleBaseChecked` under `l.mu`, while `releaseStaleBaseConflicts` and `restageHeldStaleBases` read, write, and delete without `l.mu`.
6. **Suite-grant glob joins under SQLite file path `s.Store` instead of `filepath.Dir(s.Store)`** — [`stage.go`](../../tools/tillr-drain/drain/stage.go): `stageEvidence` calls `filepath.Glob(filepath.Join(s.Store, "suite-grants", spec.RunID, "*.json"))` beneath `state.db`, so `granted` is always `false`.
7. **`ProbeDefectCommand` strips `PATH` and all environment variables** — [`steps.go`](../../tools/tillr-drain/drain/steps.go): `ProbeDefectCommand` uses `subprocenv.FromBase(s.checkProcessEnv(s.gitCeilingEnv()))` instead of `append(s.baseEnv(), s.ChildEnv...)`, running `sh -c` without `PATH`, `HOME`, or `GOPATH`.
8. **`stageCodeAudit` omits `session-id`, causing native code audits to fail with `ExitRefused`** — [`post_landing.go`](../../tools/tillr-drain/drain/post_landing.go): `stageCodeAudit` omits `SessionIDFile`, so `OpenNewSession` rejects the empty UUID.
9. **`acquitRedWithPathsOutcome` blocks items on empty `"item:"` when `routeTrunkFixer` returns `"", nil`** — [`trunk.go`](../../tools/tillr-drain/drain/trunk.go): Missing `fixerID == ""` guard calls `holdBehindTrunkFixer` with `fixerID == ""`, recording `Waiter: "item:"` (and `maybeRolling` clears `RollingRedUnfiledKind` with an empty fixer ID).
10. **Unreachable CLI subcommands (`method promote`, `method retire`, `mechanic-suite` positional checks)** — [`main.go`](../../tools/tillr-drain/main.go), [`mechanic_face.go`](../../tools/tillr-drain/mechanic_face.go): `parseFlags` rejects `fs.NArg() > 0`, making positional `<method_key>` and positional check args impossible to pass.
11. **Shallow copy of `TrunkCache.UnprovedSet` causes concurrent map read/write panic** — [`bgactors/state.go`](../../tools/tillr-drain/internal/bgactors/state.go): `CachedTrunk()` returns `s.trunkCache` without cloning `UnprovedSet`/`BlockBases` while `NoteTrunkLanding` mutates `UnprovedSet` in place.
12. **Slice aliasing corruption in `ciwatch.Watcher.PollDue`** — [`ciwatch/watcher.go`](../../tools/tillr-drain/internal/ciwatch/watcher.go): `remaining := ts.inFlight[:0]` aliases `ts.inFlight`, causing `pollCommit` error recovery to duplicate commits and resurrect completed ones.
13. **Root-module Go tests cannot match package causality in `flakequarantine`** — [`flakequarantine/quarantine.go`](../../tools/tillr-drain/internal/flakequarantine/quarantine.go): `goPkgTail` returns `""` when `modBase == "."`, making the package-tail causality branch dead code and auto-quarantining real regressions as unrelated flakes.
14. **`AcquireWorkerLease` sets `leased_until = h.At.UnixMilli()` (zero TTL)** — [`lanelease/tx_handlers.go`](../../tools/tillr-drain/internal/lanelease/tx_handlers.go): Newly acquired leases with `HasExpiry == true` immediately fail `until > now`.
15. **Permanent deadlock on >64 KiB stdout line in `originwatch.Supervisor`** — [`originwatch/supervisor.go`](../../tools/tillr-drain/internal/originwatch/supervisor.go): `bufio.Scanner` exits on `ErrTooLong` without closing the `io.PipeReader`, blocking `os/exec`'s copier and hanging `cmd.Wait()`.
16. **`activeLeasesFromRows` omits `exceptLane`/`exceptRunID` exclusion for finite leases** — [`planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go): Exclusion runs only inside `!row.LeasedUntil.Valid`, so `activeLeasesExcept` never excludes active finite leases.
17. **JSON tag typo `examiner_owner` vs `examination_owner`** — [`procguard/workers.go`](../../tools/tillr-drain/internal/procguard/workers.go): `workerPendingPayload.Examiner` always decodes `nil`, hiding live foreign-domain examiners.
18. **`AwaitBuildReader` never closes vanished build-reader `runs` rows stuck in `'running'`** — [`runhistory/build_readers.go`](../../tools/tillr-drain/internal/runhistory/build_readers.go): `TerminalRecord` returns `(nil, nil)` for `running` rows, skipping `EndNonTerminalRunRow`.
19. **`execWithNice` strips lane-shim env/PATH and `TILLR_SQLITE_TRACE`** — [`procguard/process_priority.go`](../../tools/tillr-drain/internal/procguard/process_priority.go): Calls `subprocenv.Tool(nil).Build()` instead of preserving `os.Environ()`.

### `tools/tillr/`

20. **`NamedSelectorProofCovers` trivially bypassed for parent checks** — [`heavy/status.go`](../../tools/tillr/heavy/status.go): `projectRedEvidence` passes `parent.GreenTreeSHA` instead of `currentTree`, making `proof.GreenTreeSHA == tree` unconditionally true whenever `parent.GreenTreeSHA != ""`.
21. **JSONL numeric type mismatch breaks `tillr-watch` numeric expressions, folds, and placeholders** — [`watch/file_source.go`](../../tools/tillr/watch/file_source.go), [`watch/expression.go`](../../tools/tillr/watch/expression.go): `FileSource.parseJSONL` unmarshals numbers as `float64`, whereas `expression.go` only handles `int`, `int64`, and `json.Number`.
22. **`FaultLandedNoReceipt` is dead on `ReadSnapshot`** — [`statepartition/snapshot.go`](../../tools/tillr/statepartition/snapshot.go), [`statepartition/reconcile.go`](../../tools/tillr/statepartition/reconcile.go): `ReadSnapshot` filters out `state = 'landed'`.
23. **`readNarrow` serves stale empty results after store replacement/restore** — [`store/narrowcache.go`](../../tools/tillr/store/narrowcache.go): Skips `sameEvent` identity verification when `n == 0`.
24. **Non-idempotent `pin.Rollback()` inside retryable `writeTx`** — [`store/checkpoint.go`](../../tools/tillr/store/checkpoint.go): Retrying on `SQLITE_BUSY` after `pin.Rollback()` fails with `sql.ErrTxDone`.
25. **`schemaDigest` omits post-column DDL, backfills, triggers, and version steps** — [`store/open.go`](../../tools/tillr/store/open.go): Existing stores skip `migrate()` if `SchemaVersion` is unchanged.

### `tools/tillr-view/`

26. **Data race on shared slice backing array in `itemTimelineCache`** — [`control_room_metrics.go`](../../tools/tillr-view/control_room_metrics.go): `readItemTimelinesSQL` returns `tl.changes` sharing the cached slice backing array after releasing `entry.mu`.
27. **Nil-map panic on JSON `null` body in `POST /api/v1/client-timing`** — [`perfhttp.go`](../../tools/tillr-view/perfhttp.go): `clientTimingHandler` assigns `body["client_ts"] = body["ts"]` when `body == nil`.

### `tools/tillr-item/`

28. **`PromoteOutsideWork` writes RFC3339 `TEXT` into `INTEGER` column `items.updated_at`** — [`followups.go`](../../tools/tillr-item/item/followups.go): Breaks `int64` SQL scans across all readers.
29. **`TakeCommentsWithSource` fabricates `items.event_seq = event_seq + 1` without appending an event** — [`comments.go`](../../tools/tillr-item/item/comments.go): Corrupts `event_seq` watermarks and projections.
30. **Default `Export` produces snapshots rejected by `Import` when any finished item has edit history** — [`export.go`](../../tools/tillr-item/item/export.go): `item_edit_history` is not filtered by `included[eh.ItemID]`.
31. **`Export` / `Import` drops schema columns/tables, aborts on `holds_sm_insert` trigger, and never updates `edit_revision`** — [`export.go`](../../tools/tillr-item/item/export.go), [`hold-store.sql`](../../tools/tillr-item/item/hold-store.sql).
32. **`EditItem` destroys `item_checklist_criteria` via `ON DELETE CASCADE` and wipes `live_check`** — [`edit.go`](../../tools/tillr-item/item/edit.go): `editItemTx` deletes `item_criteria` without snapshotting/restoring `item_checklist_criteria`.
33. **`.sm` drift: `SetStateWithReceipt`, `CloseAs`, and `Reopen` never increment `items.generation`** — [`state.go`](../../tools/tillr-item/item/state.go), [`lifecycle.go`](../../tools/tillr-item/item/lifecycle.go) vs [`item-store.sm`](../../tools/tillr-item/item/item-store.sm): Breaks `CurrentSplitScope` generation invalidation.

### `tools/tillr-run/`

34. **`hasDeferredLandOffer` kills live Claude `call-blocks` sessions while waiting for gate answers** — [`pause.go`](../../tools/tillr-run/run/pause.go), [`settled.go`](../../tools/tillr-run/run/settled.go): `waitForPause` calls `endRunProcesses` without checking `!blockingPaused` or `m.endingCapability != EndingCallBlocks`.
35. **Unconditional `TMPDIR`/`GOTMPDIR` overwrite with `TILLR_SCRATCH_DIR` clobbers `makeRunTmpDir` and `tmpspill.Spill`** — [`exec.go`](../../tools/tillr-run/run/exec.go): Overwrites `TMPDIR`/`GOTMPDIR` with `TILLR_SCRATCH_DIR`, bypassing `maxTMPDIRBytes = 72`.
36. **100% CPU busy-spin in `RunStopAtGap` when child closes stdout before exiting** — [`stop_at_gap.go`](../../tools/tillr-run/pihelper/stop_at_gap.go): Closed `dataCh` is never set to `nil`.

### `tools/tillr-gate/` & `tools/gate/`

37. **`shards.RunCached` returns exit 0 when sibling shards were cancelled and never ran** — [`cached.go`](../../tools/tillr-gate/shards/cached.go), [`cli.go`](../../tools/tillr-gate/shards/cli.go): Cancelled sibling shards (`errShardCancelled`) are skipped during result aggregation.
38. **`go-affected` strips leading `.` from all root dotfiles/dotdirs** — [`select.go`](../../tools/tillr-gate/goaffected/select.go): `normalizeChangedPaths` uses `strings.TrimLeft(cleaned, "./")` instead of `strings.TrimPrefix`, breaking `.tillr.toml`, `.justfile`, `.vantage.toml`, `.githooks/`, and `.gitignore` test edge matching.
39. **`go-affected` records passing whole-package verdict when a shard fails via `contradictedDisabled`** — [`runner.go`](../../tools/tillr-gate/goaffected/runner.go): Skips marking `failedPkgsSet` / `incompletePkgs` before `RecordPackageVerdict`.

### `tools/tillr-bridge/` & `tools/tillr-trace/`

40. **`validateTransitionOrder` dead-letters reopened tickets and status-less updates** — [`outbox.go`](../../tools/tillr-bridge/outbox/outbox.go): Scans nullable `$.status` into non-nullable `string` and ignores `link_id` / `state = 'dead'`.
41. **`insertTriageRoute` permanently rejects re-triaging `needs_info` replies and reopened tickets** — [`triage_store.go`](../../tools/tillr-bridge/intake/triage_store.go): Unconditionally returns `ErrStaleTriageRoute` whenever a row exists.
42. **`tillr-trace tick` can never return any rows** — [`main.go`](../../tools/tillr-trace/main.go): Discards `--last`, calls `corpus.load(nil, nil, false)` (0 runs), and never populates `TraceContext.TickID`.

### `tools/tillr-roll/`, `tools/tillr-loop/`, & `yolo-packs/`

43. **`tillr-trace` omitted from `tillr-roll` `Modules` and `CmdPrograms`** — [`types.go`](../../tools/tillr-roll/roll/types.go): `tillr trace` exits 4 in every rolled bundle.
44. **`tillr-loop gate` bypasses sibling resolution for `tillr-gate classify`** — [`loop.go`](../../tools/tillr-loop/loop/loop.go): Passes unresolved `"tillr-gate"` to `execute()`.
45. **`scoreCommit` skips downstream modules when only a shared local `replace` dependency (`tools/tillr`) changes** — [`roll.go`](../../tools/tillr-roll/roll/roll.go): Checks only `tools/<name>/` instead of transitive `localReplaceDirs`.
46. **`tillr-audit` missing from shipped `yolo-packs/tillr/pack.json` programs** — [`pack.json`](../../yolo-packs/tillr/pack.json): Consumer workspaces lack `tillr-audit` on `PATH` even though whale playbooks and `auditsched` invoke it.

---

## 3. P1 High Bugs and Reliability Hazards

202 P1 findings cluster into six cross-cutting failure families:

1. **Concurrency & Data Races:**
   - Unsynchronized `l.cfg.Policy` / `l.policyState` reads across `tillr-drain/drain/` ([`seat_review.go`](../../tools/tillr-drain/drain/seat_review.go), [`parallel.go`](../../tools/tillr-drain/drain/parallel.go), [`pass.go`](../../tools/tillr-drain/drain/pass.go), [`split.go`](../../tools/tillr-drain/drain/split.go), [`workflow.go`](../../tools/tillr-drain/drain/workflow.go), [`loop.go`](../../tools/tillr-drain/drain/loop.go), [`blocked.go`](../../tools/tillr-drain/drain/blocked.go), [`already_on_trunk.go`](../../tools/tillr-drain/drain/already_on_trunk.go)).
   - Unsynchronized `setHooks` ([`definition/store.go`](../../tools/tillr/definition/store.go)), `VantageQuestions.questions` ([`vantage.go`](../../tools/tillr/vantage/vantage.go)), `syncFileIndex` ([`packmirror.go`](../../tools/tillr/packmirror/packmirror.go)), `conflictcache.readCrossTx` ([`cache.go`](../../tools/tillr-drain/internal/conflictcache/cache.go)), `pathclaims.diffCache` ([`pathclaims.go`](../../tools/tillr-drain/internal/pathclaims/pathclaims.go)), `treeMemory.refreshBinding` ([`memory.go`](../../tools/tillr-gate/memory.go)), and `EndSettled`/`cmd.ProcessState` ([`stop_at_gap.go`](../../tools/tillr-run/pihelper/stop_at_gap.go)).
2. **SQLite Lock / WAL-Pinning Violations:**
   - External `git`, `vantage-check`, and `tillr-trace` subprocesses or full directory walks run inside open `WriteTx`/`ReadTx` transactions in `tillr-drain/drain/` ([`judge.go`](../../tools/tillr-drain/drain/judge.go), [`graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go), [`retries.go`](../../tools/tillr-drain/drain/retries.go)), `tillr-item/item/` ([`sync_disabled.go`](../../tools/tillr-item/item/sync_disabled.go), [`sync_charter.go`](../../tools/tillr-item/item/sync_charter.go), [`sync_design.go`](../../tools/tillr-item/item/sync_design.go), [`reconcile.go`](../../tools/tillr-item/item/reconcile.go)), and `tillr-view/` ([`serve.go`](../../tools/tillr-view/serve.go), [`waiting.go`](../../tools/tillr-view/waiting.go)).
3. **Unbounded Disk, Memory, & Telemetry Growth:**
   - Full-history `ReadByKind` / `EventsOfKind` / `telemetry.ReadTelemetryWindow(0, ...)` loads in [`gate_timing.go`](../../tools/tillr-drain/internal/gatespans/gate_timing.go), [`sampler.go`](../../tools/tillr-drain/internal/readfacetiming/sampler.go), [`lease.go`](../../tools/tillr-run/run/lease.go), [`landing.go`](../../tools/tillr-land/land/landing.go), [`control_room.go`](../../tools/tillr-view/control_room.go), and [`operator_brief_store.go`](../../tools/tillr-cli/operator_brief_store.go).
   - Unpruned gate caches (`evidence/by-commit/*.lock`, `go-mod-identity/*.json`, `repo-gate`), [`terminal_artifacts.go`](../../tools/tillr-drain/internal/dirgc/terminal_artifacts.go) suffix overlap blocking terminal artifact GC, [`split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go) leaking every landed split-closing lane, and [`readSpend`](../../tools/tillr-run/run/exec.go) leaking `spend-*` temp directories.
4. **Process Lifecycle, Signal Handling, & Deadlocks:**
   - Missing process-group `SIGKILL` escalation or context cancellation in [`heavy_tree_linux.go`](../../tools/tillr-drain/heavyrun/heavy_tree_linux.go), [`heavy_tree_darwin.go`](../../tools/tillr-drain/heavyrun/heavy_tree_darwin.go) (100% CPU busy-spin), [`steps.go`](../../tools/tillr-drain/drain/steps.go) (`stopDetachedGate`), [`compact.go`](../../tools/tillr-run/pihelper/compact.go), [`claude/landing.go`](../../tools/tillr-run/claude/landing.go), [`ticketbridge/bridge.go`](../../tools/tillr-drain/internal/ticketbridge/bridge.go), [`build_check.go`](../../tools/tillr-land/land/build_check.go), and [`devreload.go`](../../tools/tillr-view/devreload.go) (blocks `/api/v1` restart for 30s).
5. **Watch Sidecar Blindness & `.sm` State-Machine Drift:**
   - `dutysched/unified.go` and `contextdag/leaves.go` query `alert_episodes` only on `state.db`, missing active alerts when the watch sidecar DB is enabled.
   - `watch-episode.sm`, `heavy-proof.sm`, `hold-lifecycle.sm`, `run-store.sm`, and `candidate-landing.sm` have unrouted or drifted transitions; [`codegen/sql.go`](../../tools/statemap/codegen/sql.go) generates retry-bound triggers that abort unrelated post-escalation column updates.
6. **Cross-Module Contract, Gate, & UI Drift:**
   - `presence.go` switches on `"drain.candidate-gated"` instead of `"drain.gated"`; `HeavyReadsChanged` misses `"."` and slashless directories; `tillr-run/extract/report.go` rejects `RESULT: no_change`; `tillr-watch/wait.go` prints timeout failure after already emitting notices; `tillr-gate/shards/cached.go` omits `CopyOnHitEnv`; `tillr-view` has broken `/items/*`, `#/run/*`, `/doc/*`, `/pass/*` links and uninvalidated WebSocket queries.

---

## 4. P2 Medium Bugs and Missing or Incomplete Work

254 P2 bugs and 92 Missing/Incomplete items span:

- **SQLite & Query Hygiene:** Unchunked `IN (...)` queries risking `SQLITE_MAX_VARIABLE_NUMBER` across `tillr-item`, `tillr-view`, `tillr-watch`, `tillr-drain/readiness`, and `tillr/statepartition`; missing `rows.Err()` checks; missing `json_valid(payload)` guards defeating partial indexes; non-atomic `os.WriteFile` overwrites in `tillr-drain`, `tillr-item`, `tillr-run`, `tillr-gate`, and `statemap`.
- **Unwired Flags, Dead Code, & Schema Drift:** `discovery.go` flag drift in `tillr-run`, `tillr-gate`, and `tillr-drain`; dead `wal_checkpoint.go` in `tillr-store`; unwired `MaxBaselineDeltaRatio` / `RunEfficiencyConfig` / `PathFence` / `telemetrydb` ring-buffer options; unused `domainpolicy` `[[patches.*]]` and `Extends` fields.
- **Subprocess Env & Trunk-Branch Assumptions:** Raw `git` calls missing `subprocenv.Git` and hardcoded `"main"` / `"refs/heads/main"` trunk refs across `tillr-drain`, `tillr-run`, `tillr/loops`, and `tools/gate`.
