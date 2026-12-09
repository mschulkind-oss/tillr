---
title: "Post-land sync reconciliation for design-to-plan promotion"
status: accepted
stage: CURRENT
verified: 2026-12-09
verified_commit: 221b82678e40acb28ecbd19c97f9b89db63d1f50
covers:
  - tools/tillr-drain/drain/sync.go
  - tools/tillr-drain/drain/judge_landing.go
  - tools/tillr-drain/drain/loop.go
  - tools/tillr-drain/drain/workflow_exit.go
  - tools/tillr-drain/drain/sync_post_landing_race_test.go
  - tools/tillr-item/item/sync_design.go
tags:
  - tillr
  - drain
  - sync
  - landing
  - reference
summary: "How tillr-drain prevents a concurrent startSyncActor pass between land.landing and completeItem from suppressing post-land document reconciliation: Loop.syncPostLanding clears l.syncedSHA under l.actors.SyncMu before calling l.refreshDocuments so tillr-item sync always runs after item-state landed and reopens mirrored item-design-* items to state=in-queue, seat=plan, and Loop.recoverJudgePublication invokes syncPostLanding after recordLandedJudge."
vantage:
  status-chip: true
---

# Post-land sync reconciliation for design-to-plan promotion

**Status:** Verified 2026-12-09 against `221b82678e40acb28ecbd19c97f9b89db63d1f50`. Built on `main`
in `21fc4c3f`. Designer's decisions [`D-PLS1`](#D-PLS1) through [`D-PLS3`](#D-PLS3) (synthesized
from the filed request and code inspection; open to owner overturn) are preserved in
[Why it's this way](#4-why-its-this-way).

When a design-seat landing commits `stage: DECIDED` onto trunk, `tillr-drain` ensures post-land
document reconciliation always runs *after* `item-state landed` records the landing transition,
even if a concurrent background `startSyncActor` pass already synced `trunkAfter` in the window
between `Steps.Land` and `completeItem`. `Loop.syncPostLanding` clears `l.syncedSHA` under
`l.actors.SyncMu` before calling `l.refreshDocuments`, and `Loop.recoverJudgePublication` invokes
`l.syncPostLanding` after `recordLandedJudge` so crash-recovered judge landings reconcile the same
way.

| Component | Lives in |
| :--- | :--- |
| Post-landing `l.syncedSHA` invalidation and reconciliation | [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go) (`Loop.syncPostLanding`, `Loop.landedChangedPaths`) |
| Crash-recovered judge-publication post-land reconciliation | [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) (`Loop.recoverJudgePublication`) |
| Document-sync short-circuit and landing call site | [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`Loop.refreshDocuments`, `Loop.landCandidate`) |
| Post-land item-state transition | [`tools/tillr-drain/drain/workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go) (`Loop.completeItem`) |
| Design-item reopening and `landings.kind = 'early'` downgrade | [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) (`reopenFinishedDesignItem`) |
| Regression coverage for race and judge-recovery parity | [`tools/tillr-drain/drain/sync_post_landing_race_test.go`](../../tools/tillr-drain/drain/sync_post_landing_race_test.go) (`TestPostLandingSyncDoesNotClobberDesignToPlanPromotion`, `TestRecoverJudgePublicationSyncsPostLanding`) |

**Reads with:** [Queue persistence](./tillr-queue-persistence.md) (document sync and store state
invariants), [Design-to-planning transition](./tillr-design-to-planning-transition.md) (automatic
`DECIDED` planning promotion and design-item reopening), and [Operating rulings](./operating-rulings.md).

**Terms:**

- **Mirrored design item (`item-design-*`):** A queue item automatically synchronized from a
  tracked design document under `docs/design/` by `tillr-item sync`
  ([Design-to-planning transition](./tillr-design-to-planning-transition.md)).
- **`trunkAfter`:** The trunk commit SHA produced by `Steps.Land` (`LandOutcome.TrunkAfter` in
  `Loop.landCandidate`) or recorded on a judge publication (`published.Judge.Options.Landed` in
  `Loop.recoverJudgePublication`).
- **`l.syncedSHA`:** The last trunk commit SHA that `Loop.refreshDocuments`
  ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)) confirmed synced,
  used to skip redundant `tillr-item sync` subprocess invocations when neither trunk nor
  `syncClearSeq` has moved.
- **`startSyncActor`:** The background actor in
  [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go) that watches tracked
  Markdown directories (`DocsWatcher`) and polls on `StorePollInterval`, serializing its
  `refreshDocuments` passes on `l.actors.SyncMu`.

---

## 1. Forced post-landing reconciliation (`Loop.syncPostLanding`)

In [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), `Loop.landCandidate`
advances trunk via `Steps.Land`, runs `Loop.completeItem`
([`tools/tillr-drain/drain/workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go)) —
which executes `Steps.Verdict` and `Steps.ItemState(..., StateLanded)` — and then calls
`Loop.syncPostLanding(ctx, candidate, landed.TrunkAfter, result)`.

`Loop.syncPostLanding` ([`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go))
enforces three steps:

1. **Scope guard:** Reads `l.landedChangedPaths(ctx, candidate, trunkAfter)` and returns
   immediately without acquiring `l.actors.SyncMu` when no changed Markdown path is a design doc
   under `docs/design/`, a companion `*-plan.md`, a configured roadmap (`docs/roadmap.md`,
   `docs/tillr/roadmap.md`, or `ProcessSteps.syncRoadmaps()`), or a `knownDocs` path already
   recorded in `items.design_doc`. Ordinary non-doc landings incur zero extra sync work.
2. **`l.syncedSHA` invalidation under `l.actors.SyncMu` ([`D-PLS1`](#D-PLS1)):** Acquires
   `l.actors.SyncMu.Lock()`, then acquires `l.mu.Lock()` to clear `l.syncedSHA = ""` and releases
   `l.mu.Unlock()` before calling `l.refreshDocuments(ctx, result)`. Because `refreshDocuments`
   checks `sha == l.syncedTrunkSHA() && clearSeq == l.syncClearSeq` before short-circuiting,
   clearing `l.syncedSHA` guarantees `refreshDocuments` runs `l.syncDocuments` at `trunkAfter` even
   if `startSyncActor` already synced `trunkAfter` before `completeItem` ran `item-state landed`.
3. **Design-item reopening and cache wake:** Running `tillr-item sync` strictly after
   `item-state landed` invokes `reopenFinishedDesignItem`
   ([`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go)) for any
   `landed` `item-design-*` row whose doc is now `stage: DECIDED`. `reopenFinishedDesignItem`
   transitions the item back to `state=in-queue` with `seat=plan`, refreshes `c1`, and downgrades
   prior `final` `landings` rows to `kind = 'early'` so the reopened item does not trip
   `FaultFinalReceiptOpen`. On success, `syncPostLanding` refreshes planner sync caches
   (`l.refreshSyncPlannerCaches(ctx)`), increments `l.actors.DocsGen`, and calls
   `l.signalPassWake()`.

---

## 2. Crash-recovery parity (`Loop.recoverJudgePublication`)

In [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go),
`Loop.recoverJudgePublication` settles a saved `judgeLandedKind` publication after a crash by
calling `l.recordLandedJudge(ctx, published)`, incrementing `result.Landed`, and calling
`l.bumpLandings(ctx)`. Immediately afterward, it invokes
`l.syncPostLanding(ctx, published, published.Judge.Options.Landed, result)` ([`D-PLS2`](#D-PLS2)),
giving crash-recovered judge landings on design documents the same post-land reconciliation
guarantee as `Loop.landCandidate`.

---

## 3. Concurrency and state-ownership invariants

- **Lock ordering:** `Loop.syncPostLanding` acquires `l.actors.SyncMu` first, then briefly takes
  `l.mu` to clear `l.syncedSHA`, and releases `l.mu` before calling `l.refreshDocuments` (which
  acquires `l.mu` internally via `syncedTrunkSHA` and when writing `l.syncedSHA`).
- **Mutual exclusion:** Both `Loop.runSyncStep` (`startSyncActor`) and `Loop.syncPostLanding` hold
  `l.actors.SyncMu` across `refreshDocuments`, so no background sync can observe the cleared
  `l.syncedSHA` mid-call or race against post-land reconciliation.
- **Retry on transient sync failure:** If `l.refreshDocuments` fails or hits a `SyncRefusedError`
  inside `syncPostLanding`, `l.syncedSHA` stays `""` rather than `trunkAfter`, so `startSyncActor`
  retries reconciliation on its next wake or `StorePollInterval` tick.
- **Single writer for design-item reopening:** `item.SetState`
  ([`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go)) remains a single-field
  state writer, while `tillr-item sync` (`reopenFinishedDesignItem` in
  [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go)) remains the
  sole writer that reopens a `landed` `item-design-*` item to `state=in-queue, seat=plan` and
  downgrades its prior `final` `landings` row to `kind = 'early'`.
- **Regression coverage ([`D-PLS3`](#D-PLS3)):**
  [`tools/tillr-drain/drain/sync_post_landing_race_test.go`](../../tools/tillr-drain/drain/sync_post_landing_race_test.go)
  pins both paths:
  - `TestPostLandingSyncDoesNotClobberDesignToPlanPromotion` reproduces the `land.landing` ->
    concurrent `refreshDocuments` (`state=in-queue, seat=plan`, `l.syncedSHA = trunkAfter`) ->
    `completeItem` (`item-state landed`) -> `syncPostLanding` sequence and verifies the item ends
    in `state=in-queue` with `seat=plan` and dispatches `ActionDispatch` on `seat=plan` without a
    manual `tillr-item sync`.
  - `TestRecoverJudgePublicationSyncsPostLanding` verifies crash-recovered judge publications run
    `syncPostLanding` after `recordLandedJudge`.

---

## 4. Why it's this way

Before `21fc4c3f`, `Loop.syncPostLanding` called `l.refreshDocuments(ctx, result)` without clearing
`l.syncedSHA`. On 2026-12-07 in `seatbench`, `item-design-design-founding` landed `stage: DECIDED`
(`land.landing` at `seq 224`), a concurrent `startSyncActor` pass promoted it to `state=in-queue,
seat=plan` (`seq 228`) and stamped `l.syncedSHA = trunkAfter`, and `completeItem` overwrote it to
`state=landed` two seconds later (`seq 231`). `syncPostLanding` then saw
`sha == l.syncedTrunkSHA()` and returned early without re-running `tillr-item sync`, leaving the
drain loop idle (`no_ordered_work: idle`) until a manual `tillr-item sync` reopened the item.

Two alternatives were rejected:

- **Guarding `item.SetState` (`tillr-item state ... landed`) against recent sync promotions:**
  Couples a single-field state writer to document-sync policy and event-log heuristics, and still
  leaves the `landings` row with `kind = 'final'` on an open `in-queue` item unless `SetState`
  duplicates `reopenFinishedDesignItem`'s `kind = 'early'` downgrade.
- **Holding `l.actors.SyncMu` across `Steps.Land` -> `completeItem` -> `syncPostLanding`:** Stalls
  `startSyncActor` (comment delivery, quota refresh, policy refresh, and unrelated doc syncs) for
  the full duration of Git merge/squash, hooks, and subprocesses, and still fails if an external
  sync already ran at `trunkAfter`.

### Designer's decisions (owner may overturn)

All entries below are **designer's decisions** (synthesized from the filed request and code
inspection on 2026-12-09), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-PLS1"></a>`D-PLS1` | **Invalidate `l.syncedSHA` under `l.actors.SyncMu` before calling `l.refreshDocuments` in `Loop.syncPostLanding`.** Keep `item.SetState` as a single-field writer and rely on `syncPostLanding` + `reopenFinishedDesignItem` to reconcile `item-design-*` to `state=in-queue, seat=plan` strictly after `item-state landed`. | Designer (from filed request; owner may overturn), 2026-12-09 (`21fc4c3f`) | Closes the `land.landing -> sync -> item-state landed` race with zero new locks, zero `struct Loop` fields, automatic retry on transient sync failure, and clean `landings.kind = 'early'` hygiene via `reopenFinishedDesignItem`. |
| <a id="D-PLS2"></a>`D-PLS2` | **Invoke `l.syncPostLanding(ctx, published, published.Judge.Options.Landed, result)` after `recordLandedJudge` in `Loop.recoverJudgePublication`.** | Designer (from code inspection; owner may overturn), 2026-12-09 (`21fc4c3f`) | Gives crash-recovered judge landings the same post-landing reconciliation guarantee as `Loop.landCandidate`. |
| <a id="D-PLS3"></a>`D-PLS3` | **Lock the race with a regression test (`TestPostLandingSyncDoesNotClobberDesignToPlanPromotion`) in `tools/tillr-drain/drain/sync_post_landing_race_test.go`.** | Designer (from filed request; owner may overturn), 2026-12-09 (`21fc4c3f`) | Reproduces `land.landing -> sync(in-queue, seat=plan) -> item-state(landed) -> syncPostLanding` and verifies the item is immediately dispatchable (`ActionDispatch`, `seat=plan`) without manual `tillr-item sync`. |
