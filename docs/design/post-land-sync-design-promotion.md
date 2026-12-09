---
title: "Prevent item-state landed from overwriting post-land sync promotion to plan seat"
status: accepted
stage: DECIDED
stage-since: 2026-12-09
updated: 2026-12-09
tags:
  - tillr
  - drain
  - sync
  - landing
  - design
summary: "Prevents a concurrent background document sync between land.landing and completeItem from causing Loop.syncPostLanding to skip re-syncing at trunkAfter, which previously left a mirrored item-design-* item stranded in state=landed with seat=plan instead of immediately dispatchable in state=in-queue."
depends-on:
  - ../reference/operating-rulings.md
  - ../reference/tillr-queue-persistence.md
vantage:
  status-chip: true
---

# Prevent item-state landed from overwriting post-land sync promotion to plan seat

**Status:** 2026-12-09. Decided; implementation has not started. Evidence verified at `52d57b1cdd94`. [`D-PLS1`](#D-PLS1) through [`D-PLS3`](#D-PLS3) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed request and code inspection), not owner rulings; the owner may overturn any of them. The single implementation task `pls1` lives in [`post-land-sync-design-promotion-plan.md`](./post-land-sync-design-promotion-plan.md).

> **In short.** When a design-seat landing commits `stage: DECIDED` onto trunk, `startSyncActor` can wake on the trunk move and run `refreshDocuments` before `completeItem` executes `item-state landed`. That early sync promotes the mirrored `item-design-*` item to `state=in-queue, seat=plan` and stamps `l.syncedSHA = trunkAfter`; `item-state landed` then overwrites the item back to `state=landed`, and `Loop.syncPostLanding` skips its post-land sync because `l.syncedSHA` already equals `trunkAfter`. Invalidating `l.syncedSHA` under `l.actors.SyncMu` before calling `refreshDocuments` in `syncPostLanding` (and invoking `syncPostLanding` in `recoverJudgePublication`) guarantees post-land sync always reconciles after `item-state landed`.

**Why it matters.** On 2026-12-07 in `seatbench`, `item-design-design-founding` landed `stage: DECIDED` (`land.landing` at `seq 224`), a concurrent sync promoted it to `state=in-queue, seat=plan` (`seq 228`), and `item-state landed` overwrote it to `state=landed` two seconds later (`seq 231`). The drain loop saw zero dispatchable items (`no_ordered_work: idle`) and stalled all lanes until a manual `tillr-item sync` re-promoted the item to `state=in-queue`.

**The shape.** Keep `Loop.syncPostLanding` (`tools/tillr-drain/drain/sync.go`) as the authoritative post-landing document reconciliation seam under `l.actors.SyncMu`, clear `l.syncedSHA` before calling `l.refreshDocuments` so an earlier concurrent `startSyncActor` pass at `trunkAfter` cannot suppress the post-land re-sync, and call `l.syncPostLanding` after `recordLandedJudge` in `Loop.recoverJudgePublication` (`tools/tillr-drain/drain/judge_landing.go`) so crash-recovered landings reconcile the same way.

**Cost.** Zero new binaries, zero store schema changes, zero new fields or mutexes on `struct Loop`, zero new domain `.go` files in `tools/tillr-drain/drain/`, and one extra `tillr-item sync` subprocess only on landings that touch a design doc, companion plan, or roadmap when a background sync already raced ahead at the same `trunkAfter`.

**Start at [Section 2](#2-post-landing-sync-reconciliation-invariants)** — the invalidation rule, crash-recovery parity, and regression coverage.

**Needs your ruling:** None. All three decisions are pure concurrency-correctness invariants under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-PLS1`](#D-PLS1)–[`D-PLS3`](#D-PLS3) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./post-land-sync-design-promotion-plan.md) (`pls1` implementation slice) and [Queue persistence reference](../reference/tillr-queue-persistence.md) (document sync and store state invariants).

---

## 1. Diagnosis

Verified on `52d57b1cdd94` on 2026-12-09 across [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go), [`tools/tillr-drain/drain/workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go), [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go), and [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go):

1. **Trunk advances before `item-state landed` runs.** In `Loop.landCandidate` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)), `Steps.Land` moves the trunk branch to `landed.TrunkAfter` and records `land.landing` before `Loop.completeItem` ([`tools/tillr-drain/drain/workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go)) runs `Steps.Verdict` and `Steps.ItemState(..., StateLanded)`.
2. **Background sync can race into the window between `Steps.Land` and `completeItem`.** `Loop.startSyncActor` ([`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go)) watches tracked Markdown directories via `DocsWatcher` (50 ms debounce) and polls on `StorePollInterval`. When trunk moves to `trunkAfter` with `stage: DECIDED`, `runSyncStep` acquires `l.actors.SyncMu` and calls `Loop.refreshDocuments` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)):
   - `refreshDocuments` observes `sha == trunkAfter != l.syncedTrunkSHA()`, runs `tillr-item sync`, promotes the mirrored `item-design-*` item to `state=in-queue, seat=plan`, and sets `l.syncedSHA = trunkAfter`.
3. **`item-state landed` overwrites `state=in-queue` to `state=landed`, and `syncPostLanding` silently skips reconciliation.**
   - `completeItem` then calls `Steps.ItemState(ctx, c.ItemID, c.RunID, StateLanded)`, which runs `tillr-item state` (`item.SetState` in [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go)) and sets `items.state = 'landed'` while leaving `seat = 'plan'`.
   - `landCandidate` then calls `Loop.syncPostLanding(ctx, candidate, landed.TrunkAfter, result)` ([`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go)).
   - `syncPostLanding` acquires `l.actors.SyncMu` and calls `l.refreshDocuments(ctx, result)`. Because `l.syncedSHA` is already `trunkAfter` (and `clearSeq == l.syncClearSeq`), `refreshDocuments` returns early without running `l.syncDocuments`.
4. **`tillr-item sync` already knows how to reopen a landed design item cleanly.** In [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go), when `tillr-item sync` runs against a `stage: DECIDED` design doc whose mirrored `item-design-*` row is in `state=landed`, `reopenFinishedDesignItem` transitions the item back to `state=in-queue` with `seat=plan`, refreshes `c1`, and marks prior `final` rows in `landings` as `kind = 'early'` so the open item does not violate `FaultFinalReceiptOpen`. The only reason that reopen never ran in the live loop was `refreshDocuments`'s `l.syncedSHA` short-circuit.
5. **Judge-publication crash recovery omits `syncPostLanding`.** In [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go), `Loop.recoverJudgePublication` calls `recordLandedJudge` (which transitions item state to `landed`) without calling `l.syncPostLanding(ctx, published, published.Judge.Options.Landed, result)`.

---

## 2. Post-landing sync reconciliation invariants

### 2.1 Force post-landing `refreshDocuments` in `Loop.syncPostLanding` (`D-PLS1`)

Inside `Loop.syncPostLanding` ([`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go)), after acquiring `l.actors.SyncMu.Lock()` and before calling `l.refreshDocuments(ctx, result)`:

- Clear `l.syncedSHA` to `""` under `l.mu.Lock()`.
- Call `l.refreshDocuments(ctx, result)` as today, followed by `l.refreshSyncPlannerCaches(ctx)`, `l.actors.DocsGen.Add(1)`, and `l.signalPassWake()`.

Behavior and concurrency guarantees:

- **Mutual exclusion:** Both `Loop.runSyncStep` (called by `startSyncActor`) and `Loop.syncPostLanding` hold `l.actors.SyncMu` for the full duration of `refreshDocuments`. No concurrent `startSyncActor` pass can observe the cleared `l.syncedSHA` mid-call or race against `syncPostLanding`.
- **Idempotency when no race occurred:** When `startSyncActor` did not run before `completeItem`, `l.syncedSHA` already differed from `trunkAfter`, so clearing it changes zero behavior and adds zero extra sync calls.
- **Recovery on transient sync failure:** If `l.refreshDocuments` fails or receives a `SyncRefusedError` inside `syncPostLanding`, `l.syncedSHA` remains `""` rather than `trunkAfter`, so `startSyncActor` automatically retries reconciliation on its next wake or `StorePollInterval` tick.
- **Final landing receipt hygiene:** Running `tillr-item sync` strictly after `item-state landed` exercises `reopenFinishedDesignItem` ([`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go)), which both restores `state=in-queue, seat=plan` and rewrites prior `final` `landings` rows to `kind = 'early'`, preventing `FaultFinalReceiptOpen` / `invalid-tuple` faults.
- **Scope guard preserved:** `syncPostLanding` still returns immediately when `changedPaths` touches no design doc, companion plan, configured roadmap, or `knownDocs` entry, so ordinary non-doc landings incur zero extra sync cost.

### 2.2 Parity on judge-publication crash recovery (`D-PLS2`)

In `Loop.recoverJudgePublication` ([`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)), after `recordLandedJudge(ctx, published)` and `bumpLandings(ctx)` succeed:

- Call `l.syncPostLanding(ctx, published, published.Judge.Options.Landed, result)` so a crash-recovered judge landing on a design doc follows the exact same post-landing reconciliation invariant as `Loop.landCandidate`.

### 2.3 Alternatives considered and rejected

| Alternative | Disposition |
| :--- | :--- |
| Guard `item.SetState` (`tillr-item state ... landed`) to inspect recent sync events and refuse or no-op when a newer sync promoted the item to `seat=plan` | **Rejected.** Couples `item.SetState` (a single-field state writer) to document-sync policy and event-log heuristics, and still leaves the `landings` row with `kind = 'final'` on an open `in-queue` item unless `SetState` duplicates `reopenFinishedDesignItem`'s `kind = 'early'` rewrite. |
| Hold `l.actors.SyncMu` across the entire `Steps.Land` -> `completeItem` -> `syncPostLanding` sequence | **Rejected.** Holds `SyncMu` across Git merge/squash, hooks, and `verdict`/`item-state` subprocesses, stalling `startSyncActor` (comment delivery, quota refresh, policy refresh, unrelated doc syncs) for the full landing duration; also does not help if an external sync already ran at `trunkAfter`. |

### 2.4 Regression test coverage (`D-PLS3`)

Add a regression test in `tools/tillr-drain/drain/sync_post_landing_race_test.go` (`TestPostLandingSyncDoesNotClobberDesignToPlanPromotion`) that reproduces the exact `land.landing` -> concurrent `refreshDocuments` (`state=in-queue, seat=plan`, `l.syncedSHA = trunkAfter`) -> `completeItem` (`item-state landed`) -> `syncPostLanding` sequence on a mirrored `item-design-*` item transitioning from `stage: DESIGN` to `stage: DECIDED`:

- Asserts the item ends in `state=in-queue` with `seat=plan`.
- Asserts the planner immediately selects `ActionDispatch` on `seat=plan` without any manual `tillr-item sync`.
- Obeys `TestArchitecture` in `tools/tillr-drain` (only `*_test.go` added under `drain/`, zero new fields/mutexes on `struct Loop`).

---

## 3. State ownership, invariants, and verification

- **Single writer for `l.syncedSHA` reconciliation:** `l.actors.SyncMu` serializes all `refreshDocuments` callers (`runSyncStep` and `syncPostLanding`); `l.mu` guards reads and writes of `l.syncedSHA`.
- **Single writer for design-item reopening:** `tillr-item sync` (`reopenFinishedDesignItem` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go)) remains the sole writer that reopens a `landed` `item-design-*` item to `state=in-queue, seat=plan` and downgrades its prior `final` landing row to `kind = 'early'`.
- **Architecture constraints (`TestArchitecture`):** No new domain `.go` file is added under `tools/tillr-drain/drain/`, `*_bridge.go` files are untouched, and `struct Loop` gains zero fields or mutexes.
- **Formatting and pack mirror:** Run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request, `amend-item-request-4beed83b59-1`, and code inspection on 2026-12-09), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-PLS1"></a>`D-PLS1` | **Invalidate `l.syncedSHA` under `l.actors.SyncMu` before calling `l.refreshDocuments` in `Loop.syncPostLanding`.** Keep `item.SetState` as a single-field writer and rely on `syncPostLanding` + `reopenFinishedDesignItem` to reconcile `item-design-*` to `state=in-queue, seat=plan` strictly after `item-state landed`. | Designer (from filed request), 2026-12-09 | Closes the `land.landing -> sync -> item-state landed` race with zero new locks, zero `struct Loop` fields, automatic retry on transient sync failure, and clean `landings.kind = 'early'` hygiene via `reopenFinishedDesignItem`. |
| <a id="D-PLS2"></a>`D-PLS2` | **Invoke `l.syncPostLanding(ctx, published, published.Judge.Options.Landed, result)` after `recordLandedJudge` in `Loop.recoverJudgePublication`.** | Designer (from code inspection), 2026-12-09 | Gives crash-recovered judge landings the same post-landing reconciliation guarantee as `Loop.landCandidate`. |
| <a id="D-PLS3"></a>`D-PLS3` | **Lock the race with a regression test (`TestPostLandingSyncDoesNotClobberDesignToPlanPromotion`) in `tools/tillr-drain/drain/sync_post_landing_race_test.go`.** | Designer (from filed request), 2026-12-09 | Reproduces `land.landing -> sync(in-queue, seat=plan) -> item-state(landed) -> syncPostLanding` and verifies the item is immediately dispatchable (`ActionDispatch`, `seat=plan`) without manual `tillr-item sync`. |
