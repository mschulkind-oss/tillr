---
title: "Preserve evalCache and skip no-op WriteState in sidecar Evaluator"
status: accepted
stage: DECIDED
stage-since: 2026-12-13
updated: 2026-12-13
tags:
  - tillr
  - watch
  - sidecar
  - performance
  - design
summary: "Specifies incremental evalCache derivation, pure read-side planning before WriteState, and piggybacked source_cursors updates for Evaluator in sidecar store mode (State != nil and Store != nil), eliminating full-rule re-evaluation and no-op watch.db writes on unrelated state.db commits."
depends-on:
  - general-agent-watch.md
  - tillr-watch.md
vantage:
  status-chip: true
---

# Preserve `evalCache` and skip no-op `WriteState` in sidecar `Evaluator`

**Status:** 2026-12-13. Decided; implementation has not started. Verified against `6af375198b0b`. [`D-WSC1`](#D-WSC1) through [`D-WSC4`](#D-WSC4) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed request and the existing [`tools/tillr/watch`](../../tools/tillr/watch/) contracts), not owner rulings; the owner may overturn any of them.

> **In short.** When `Evaluator` runs in sidecar store mode (`State` backed by `watch.db` and `Store` backed by read-only `state.db`), `evaluateStateRules` must reuse the store-backed `evalCache` derivation path in one `Store.ReadTx`, plan all watch mutations purely before opening `State.WriteState`, and skip standalone `source_cursors` writes on pure sequence advances so unrelated `state.db` commits perform zero `watch.db` writes.

**Why it matters.** Switching `tillr-watch` to `OpenSidecar` routes every pass through `evaluateStateRules`, which currently re-queries `state.db` per rule via `TillrStoreSource.ReadWindow` without `evalCache` and unconditionally opens `WriteState` on `watch.db` to bump `source_cursors.seq` on every unrelated commit. That causes `TestWatchWaitIdleUnderStoreWritesAndDeliversAlert` (<5%), `TestWatchWaitPreservesEvalCacheUnderStoreWrites` (<10%), and `TestWatchWaitIdleCPUWithUnsettledRemindersUnderCommits` (<5%) to exceed their idle CPU budgets.

**The shape.** Add a sidecar store fast path in `evaluateStateRules` (`tools/tillr/watch/state_eval.go`) that shares `evalCache` (`syncKinds`, `loadActiveSeedEvents`, `deriveCached`, `withSchemaCache`, `definitionHash`, `git`), plans episode transitions, silence lifts, baselines, auto-settlement, and escalations against the read snapshot, and opens `State.WriteState` only when real mutations or required cursor writes exist.

**Cost.** Scoped to `tools/tillr/watch` (`state_eval.go` and targeted tests) plus `just pack-sync`; zero schema changes to `state.db` or `watch.db`, and standalone `--state` mode (`Store == nil`) keeps its existing source-driven path untouched.

**Start at [Section 2](#2-sidecar-evaluation-planning-and-cursor-write-policy)** — the three architectural changes (`D-WSC1`–`D-WSC3`) and concurrency rules (`D-WSC4`).

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), the filed request and existing `tools/tillr/watch` contracts settle every behavioral boundary; designer's decisions [`D-WSC1`](#D-WSC1)–[`D-WSC4`](#D-WSC4) remain open to owner review and overturn.

**Reads with:** [General agent watch](./general-agent-watch.md) (`source_cursors` and standalone `--state` SQLite schema), [the tillr-watch design](./tillr-watch.md) (episode lifecycle and escalation rules).

---

## 1. Diagnosis

Verified against `6af375198b0b` on 2026-12-13 across [`tools/tillr/watch/eval.go`](../../tools/tillr/watch/eval.go), [`tools/tillr/watch/state_eval.go`](../../tools/tillr/watch/state_eval.go), [`tools/tillr/watch/tillr_source.go`](../../tools/tillr/watch/tillr_source.go), [`tools/tillr/watch/sidecar.go`](../../tools/tillr/watch/sidecar.go), and [`tools/tillr/watch/pattern.go`](../../tools/tillr/watch/pattern.go):

1. **Sidecar store mode** *(coined here: `Evaluator` configured with both `State != nil` for `watch.db` and `Store != nil` for read-only `state.db`, opened via `OpenSidecar`)* enters `evaluateStateRules` from `Evaluator.evaluateRules` because `if e.State != nil` runs before the `e.Store != nil` cached path.
2. **Per-rule uncached event queries.** `evaluateStateRules` sets `e.Source = e.storeSource()` when `e.Source == nil` and calls `deriveFromState` -> `deriveSourceRules` -> `deriveFromSource` -> `TillrStoreSource.ReadWindow`. `ReadWindow` opens a separate `Store.ReadTx` and runs a full `WHERE ts >= ? AND ts <= ? AND kind IN (...)` scan per rule, never consulting `Evaluator.cache` (`evalCache`), `TillrStoreSource.syncKinds`, `loadActiveSeedEvents`, or `deriveCached`.
3. **Unconditional `WriteState` on every pass.** `evaluateStateRules` opens `e.State.WriteState` unconditionally before planning any episode, silence, baseline, or escalation mutations. Inside `WriteState`, `if hasCursor` unconditionally appends a `source_cursors` upsert for `startHead` (`state.db` `EventHeadSeq()`). Every unrelated `state.db` commit advances `startHead`, acquires the `watch.db` SQLite write lock, and writes WAL frames even when zero rules changed state.
4. **Pre-sidecar baseline.** The legacy `e.Store != nil && e.State == nil` path in `Evaluator.evaluateRules` (`tools/tillr/watch/eval.go`) initializes `e.cache = newEvalCache(e.Store)`, calls `e.deriveRules` (`syncKinds` + `deriveCached`) once per pass, plans all changes and escalations against the read snapshot, and returns `nil, nil` without opening a write transaction whenever `len(changes) == 0 && len(escTransitions) == 0`.

---

## 2. Sidecar evaluation, planning, and cursor write policy

### 2.1 Reuse `evalCache` in sidecar store mode (`D-WSC1`)

When `e.State != nil && e.Store != nil` and `e.Source` is either `nil` or a `*TillrStoreSource`, `evaluateStateRules` runs the store-backed incremental derivation path instead of `deriveSourceRules`:

- Initialize `e.cache = newEvalCache(e.Store)` whenever `e.cache == nil || e.cache.sourceKey != e.Store`.
- Read `state.db` in a single `Store.ReadTx` per pass to obtain `startHead` (`EventHeadSeq()`), charter scope (`charterNameForReaderWith`), fixer candidate SHAs (`readFixerCandidateSHAs`), and rule derivation via `e.deriveRules` (`TillrStoreSource.syncKinds`, `loadActiveSeedEvents`, `deriveCached`).
- Reuse `e.cache.git` for `readGit` and `readFixerAncestors`, `e.cache.definitionHash` for `ruleDefinitionChangedWith` / `effectiveLoadedSeqWith` / `planBaselinesWith`, and `withSchemaCache` for `watch.db` snapshot reads.
- When `e.Store == nil` (standalone `--state` mode) or when a caller supplies a custom non-`*TillrStoreSource` `e.Source`, keep the existing `deriveFromState` / `deriveSourceRules` path unchanged.
- **Degenerate inputs:** When `rules` is empty or `startHead == 0`, `syncKinds` returns `nil` without querying `events`, and derivation produces empty results cleanly.
- **Rejected alternative:** Adding a second parallel incremental cache inside `TillrStoreSource.ReadWindow` was rejected because `ReadWindow` is called once per rule without the cross-rule `activeSnapshot`, `baselines`, `activeSeedEvents`, or `kindAllowedKeys` union that `syncKinds` and `deriveCached` rely on, and duplicating cache state would create divergence between store mode and sidecar mode.

### 2.2 Pure planning before effectful `WriteState` (`D-WSC2`)

Separate pure mutation planning from the effectful `watch.db` write shell in `evaluateStateRules` (preserving the single-writer boundary: `watch.db` is the sole store for watch mutations, while `state.db` stays strictly read-only):

- **Pure planning phase (read-only):** Against the `State.ReadState` snapshot (`snap`, including `snap.view.baselines`, `snap.view.active`, `snap.view.cursor`, `snap.token`, and `silences` loaded during the read snapshot) and the `Store.ReadTx` reader (`rawRd`), plan:
  1. `silences.evaluateAutoLift` and `changes.liftSilences`,
  2. per-rule `changes.reconcile` and `changes.resolveTerminalRemaining` (using `newStoreItemTerminal` scoped to `candidateItemTerminalIDs`),
  3. `changes.autoSettleInvestigated` (reading `state.db` via `rawRd` when `e.Store != nil`),
  4. `changes.planBaselinesWith`, and
  5. `e.planEscalations` (when `e.Store != nil`).
- **Zero-write fast path:** Compute `needsCursorWrite` per [`D-WSC3`](#D-WSC3). When `len(changes) == 0 && len(escTransitions) == 0 && !needsCursorWrite`, return `results, nil` directly without calling `e.State.WriteState`.
- **Effectful write phase:** Open `e.State.WriteState` only when at least one mutation or required cursor write exists. Re-check `readStateToken(tx, sourceID) == snap.token` inside the write transaction; if another writer mutated `watch.db` concurrently, abort the write without applying changes and retry the pass. Apply `changes` (including the piggybacked `source_cursors` upsert when `hasCursor`), run `applyEscalationsDeferred` when `len(escTransitions) > 0`, and dispatch owner notices after commit.
- **Rejected alternative:** Opening `State.WriteState` unconditionally and returning early inside the write callback when `len(changes) == 0` was rejected because `SQLiteState.WriteState` still acquires the SQLite `BEGIN IMMEDIATE` write transaction lock on every unrelated `state.db` commit, burning CPU and blocking concurrent `watch.db` readers/writers.

### 2.3 Skip standalone `source_cursors` writes for pure `seq` advances in sidecar mode (`D-WSC3`)

In sidecar store mode (`e.Store != nil` with `*TillrStoreSource`), `source_cursors` in `watch.db` is a secondary cursor (`state.db` already holds the authoritative `EventHeadSeq()`). Therefore:

- **When `needsCursorWrite` is `true` (standalone write required):**
  1. Initial seeding: `!snap.view.hasEpoch` (no `source_cursors` row exists yet for `sourceID`), when `hasCursor` is true.
  2. Epoch rotation: `snap.view.hasEpoch && snap.view.epoch != passEpoch` (resets `watch_rule_baselines` and records the new epoch).
  3. Standalone `CursorSource` metadata changes (non-store `--state` mode): `passCursor.ByteOffset != snap.view.cursor.ByteOffset || passCursor.Dev != snap.view.cursor.Dev || passCursor.Ino != snap.view.cursor.Ino || passCursor.Extra != snap.view.cursor.Extra || passCursor.Checkpoints != nil`.
- **When `needsCursorWrite` is `false` (skip standalone write; piggyback onto real writes):**
  - Pure `seq` advances in sidecar store mode (`snap.view.hasEpoch && snap.view.epoch == passEpoch` and no `CursorSource` byte/inode/extra/checkpoint change) do **not** open `WriteState` on their own.
  - Whenever `WriteState` **is** opened for any real watch mutation (`len(changes) > 0 || len(escTransitions) > 0`), the pass piggybacks the `source_cursors` upsert (`seq = startHead`) into the same transaction, maintaining the invariant `source_cursors.seq >= last_observed_seq` for every persisted episode mutation.
- **Existing state on upgrade:** Existing `watch.db` files created by `OpenSidecar` (`ensureSidecarMigrated` in `tools/tillr/watch/sidecar.go`) already have a seeded `source_cursors` row (`hasEpoch == true, epoch == 1`), so they immediately benefit from zero-write idle passes without migration. Fresh `watch.db` files seed `source_cursors` once on the first pass (`!hasEpoch`) and are zero-write on subsequent idle passes.
- **Rejected alternatives:**
  1. *Writing `source_cursors` on every `state.db` `seq` advance* was rejected because every unrelated `state.db` commit acquires a `watch.db` write lock and writes WAL frames, directly causing the idle CPU budget failures in `TestWatchWaitIdleUnderStoreWritesAndDeliversAlert`, `TestWatchWaitPreservesEvalCacheUnderStoreWrites`, and `TestWatchWaitIdleCPUWithUnsettledRemindersUnderCommits`.
  2. *Periodic or throttled `source_cursors` flushes (for example every N seconds or every K commits)* was rejected because it still issues unnecessary background writes to an idle `watch.db`, introduces an arbitrary flush-interval knob with no correctness benefit when `state.db` is authoritative, and complicates retry semantics.
  3. *Omitting `source_cursors` completely in sidecar mode* was rejected because `stateHeadSeq` (`tools/tillr/watch/state.go`) and `readSourceCursor` (`tools/tillr/watch/state_eval.go`) rely on `source_cursors` for epoch/baseline anchoring and for `watch.db`-only readers.

### 2.4 Concurrency, retries, and standalone `--state` isolation (`D-WSC4`)

- **Optimistic concurrency on `watch.db`:** `readStateToken` (`tools/tillr/watch/state_eval.go`) hashes `watch_events`, `alert_episodes`, `watch_rule_baselines`, `watch_rule_overrides`, `watch_silences`, and `source_cursors.epoch` (intentionally excluding `source_cursors.seq`). If `readStateToken` changes between `ReadState` and `WriteState`, the write callback sets `stale = true`, makes zero writes, and the outer loop retries with a bounded backoff matching the pre-sidecar `stalePlanDelay` schedule (50ms initial, doubling to 500ms, capped at 5s) so continuous concurrent writers cannot pin the evaluator in a tight CPU loop.
- **Git fact invalidation:** On `errNewGitFact`, the pass retries immediately without writing `watch.db`.
- **Cache lifetime across retries:** `e.cache` tracks `lastSeq` monotonically per event kind against `state.db` (`sourceKey == e.Store`), so a `watch.db` stale-snapshot retry or `errNewGitFact` retry retains cached event kinds instead of re-scanning `state.db`.
- **Error handling:** Any read error from `state.db` or `watch.db` returns immediately without opening `WriteState`; any `WriteState` error returns immediately without dispatching owner notices.
- **Rejected alternative:** Holding `State.WriteState` open across `Store.ReadTx` and rule derivation was rejected because it serializes all `watch.db` readers behind `state.db` scans and Git subprocesses, re-introducing lock contention and breaking the read-before-write snapshot model of `evaluateStateRules`.

---

## 3. Verification and observable outcomes

What done looks like (observable behavior verifiable by targeted tests in `tools/tillr/watch` and `tools/tillr-watch`):

1. **Incremental cache reuse in sidecar mode:** With `Evaluator{State: sidecarState, Store: readOnlyStore}`, repeated `EvaluateRules` passes under unrelated `state.db` commits advance `evalCache` incrementally (`syncKinds` queries only `seq > lastSeq`, `onEventQuery` does not re-scan historical windows) and skip unchanged rules via `deriveCached`.
2. **Zero `WriteState` on unrelated commits:** After the initial baseline/cursor seeding pass, unrelated `state.db` commits open zero `WriteState` transactions on `watch.db` (zero WAL growth on `watch.db`) while `source_cursors.seq` advances on the next pass that mutates an episode, silence, baseline, or escalation.
3. **Standalone `--state` preservation:** `Store == nil` evaluators with `CursorSource` (`file_source`, `git_source`, `process_source`) continue persisting `(epoch, seq, byte_offset, dev, ino)` and `Extra`/`Checkpoints` in `source_cursors` on every cursor change.
4. **CPU budget parity:** When `tillr-watch` uses `OpenSidecar`, `TestWatchWaitIdleUnderStoreWritesAndDeliversAlert` (<5%), `TestWatchWaitPreservesEvalCacheUnderStoreWrites` (<10%), and `TestWatchWaitIdleCPUWithUnsettledRemindersUnderCommits` (<5%) stay within their CPU budgets.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request and existing `tools/tillr/watch` contracts on 2026-12-13), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-WSC1"></a>`D-WSC1` | **Reuse the store-backed `evalCache` path (`syncKinds`, `loadActiveSeedEvents`, `deriveCached`, `withSchemaCache`, `definitionHash`, `git`) in one `Store.ReadTx` when `Evaluator` runs in sidecar store mode (`State != nil`, `Store != nil`, `Source` nil or `*TillrStoreSource`).** | Adding a second per-rule cache inside `TillrStoreSource.ReadWindow`. | Designer (from filed request), 2026-12-13 | `ReadWindow` lacks cross-rule `activeSnapshot`, `baselines`, and `kindAllowedKeys` union; sharing `evalCache` avoids cache divergence and eliminates per-rule full-window event scans. |
| <a id="D-WSC2"></a>`D-WSC2` | **Plan all watch mutations (episodes, silences, terminal items, auto-settlement, baselines, escalations) purely against read snapshots before opening `State.WriteState`, and skip `WriteState` when zero mutations and zero required cursor writes exist.** | Opening `State.WriteState` unconditionally and returning early inside the write transaction when nothing changed. | Designer (from filed request), 2026-12-13 | Matches the pre-sidecar `len(changes) == 0 && len(escTransitions) == 0` fast path and avoids acquiring SQLite `BEGIN IMMEDIATE` write locks on `watch.db` during idle passes. |
| <a id="D-WSC3"></a>`D-WSC3` | **Skip standalone `source_cursors` writes for pure `seq` advances in sidecar store mode; piggyback cursor updates onto real writes.** Write `source_cursors` on initial seeding (`!hasEpoch`), epoch rotation, standalone `CursorSource` metadata changes, or any pass that already opens `WriteState` for real watch mutations. | (1) Writing `source_cursors` on every `state.db` `seq` advance; (2) periodic/throttled timer-based cursor flushes; (3) omitting `source_cursors` entirely in sidecar mode. | Designer (from filed request), 2026-12-13 | Stops unrelated `state.db` commits from acquiring `watch.db` write locks and writing WAL frames, avoids an arbitrary flush-timer knob, keeps `source_cursors.seq >= last_observed_seq` for all mutated episodes, and preserves standalone `--state` restart behavior. |
| <a id="D-WSC4"></a>`D-WSC4` | **Keep optimistic `readStateToken` validation inside `WriteState` with bounded stale-snapshot backoff (50ms–5s) while retaining `evalCache` across retries and leaving standalone `--state` (`Store == nil`) untouched.** | Holding `State.WriteState` open across `Store.ReadTx` and rule derivation, or invalidating `evalCache` on every `watch.db` retry. | Designer (from filed request), 2026-12-13 | Preserves read-before-write concurrency on `watch.db`, prevents CPU spin under concurrent writers, and avoids redundant `state.db` event scans on retry. |
