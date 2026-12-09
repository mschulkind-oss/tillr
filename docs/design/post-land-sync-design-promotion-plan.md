---
title: "Prevent item-state landed from overwriting post-land sync promotion to plan seat — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-09
planning-actions: none
depends-on:
  - post-land-sync-design-promotion.md
summary: "Surveyed at commit 52d57b1cdd94: single-commit build slice (pls1) clearing l.syncedSHA under l.actors.SyncMu in Loop.syncPostLanding, calling syncPostLanding in Loop.recoverJudgePublication, and adding TestPostLandingSyncDoesNotClobberDesignToPlanPromotion in tools/tillr-drain/drain with zero open-question waits."
---

# Prevent item-state landed from overwriting post-land sync promotion to plan seat — implementation plan

**Design:** [`post-land-sync-design-promotion.md`](./post-land-sync-design-promotion.md)
**Tree surveyed at:** `52d57b1cdd94` (2026-12-09)

Precedence: the design wins on behavior, the tree wins on fact, this file is advice and is the first thing to be wrong. All decisions ([`D-PLS1`](./post-land-sync-design-promotion.md#D-PLS1)–[`D-PLS3`](./post-land-sync-design-promotion.md#D-PLS3)) are designer's decisions (synthesized from the filed request and code inspection), which the owner may overturn. Task `pls1` waits on zero open questions.

## Ground truth on HEAD (`52d57b1cdd94`)

- **`tools/tillr-drain/drain/sync.go`** (`Loop.syncPostLanding`) acquires `l.actors.SyncMu.Lock()` and calls `l.refreshDocuments(ctx, result)` without clearing `l.syncedSHA`.
- **`tools/tillr-drain/drain/loop.go`** (`Loop.refreshDocuments`) short-circuits and returns early without running `l.syncDocuments` whenever `sha == l.syncedTrunkSHA() && clearSeq == l.syncClearSeq`.
- **`tools/tillr-drain/drain/loop.go`** (`Loop.landCandidate`) runs `Steps.Land` -> `completeItem` (which executes `Steps.Verdict` -> `Steps.ItemState(..., StateLanded)`) -> `l.syncPostLanding(ctx, candidate, landed.TrunkAfter, result)`.
- **`tools/tillr-drain/drain/judge_landing.go`** (`Loop.recoverJudgePublication`) runs `recordLandedJudge` and `bumpLandings` without calling `l.syncPostLanding`.
- **`tools/tillr-item/item/sync_design.go`** (`reopenFinishedDesignItem`) already transitions a `landed` `item-design-*` item whose doc is `stage: DECIDED` back to `state=in-queue`, `seat=plan`, refreshes `c1`, and marks prior `final` `landings` rows as `kind = 'early'`.

## Map and traps

- **Lock ordering in `Loop.syncPostLanding`:** Acquire `l.mu.Lock()` to clear `l.syncedSHA = ""` only *after* `l.actors.SyncMu.Lock()` is held, and release `l.mu.Unlock()` before calling `l.refreshDocuments(ctx, result)` (`refreshDocuments` acquires `l.mu.Lock()` internally via `syncedTrunkSHA` and when writing `l.syncedSHA`).
- **Crash-recovery parity:** In `Loop.recoverJudgePublication` ([`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)), call `l.syncPostLanding(ctx, published, published.Judge.Options.Landed, result)` after `recordLandedJudge` and `bumpLandings` so crash-recovered judge landings reconcile design docs identically to `landCandidate`.
- **`TestArchitecture` in `tools/tillr-drain`:** Do not add a new domain `.go` file under `tools/tillr-drain/drain/` (only `*_test.go` is permitted), do not touch `*_bridge.go` files, and do not add fields or mutexes to `struct Loop`.
- **Formatting and pack mirror:** Stage new/edited files, run `just format`, then run `just pack-sync` and verify with `go run -C tools/tillr ./cmd/pack-sync-check`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task pls1: Invalidate `syncedSHA` in `Loop.syncPostLanding`, add recovery parity, and add post-land sync race regression test

In [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go) (`Loop.syncPostLanding`), clear `l.syncedSHA = ""` under `l.mu.Lock()` (while `l.actors.SyncMu` is held, releasing `l.mu` before calling `l.refreshDocuments`) so a concurrent `startSyncActor` pass that already synced `trunkAfter` before `completeItem` finished `item-state landed` cannot cause `refreshDocuments` to skip re-syncing at `trunkAfter` ([Section 2.1](./post-land-sync-design-promotion.md#21-force-post-landing-refreshdocuments-in-loopsyncpostlanding-d-pls1), [`D-PLS1`](./post-land-sync-design-promotion.md#D-PLS1)). In [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) (`Loop.recoverJudgePublication`), call `l.syncPostLanding(ctx, published, published.Judge.Options.Landed, result)` after `recordLandedJudge` and `bumpLandings` ([Section 2.2](./post-land-sync-design-promotion.md#22-parity-on-judge-publication-crash-recovery-d-pls2), [`D-PLS2`](./post-land-sync-design-promotion.md#D-PLS2)). Add `TestPostLandingSyncDoesNotClobberDesignToPlanPromotion` in `tools/tillr-drain/drain/sync_post_landing_race_test.go` reproducing the `land.landing -> refreshDocuments(in-queue, seat=plan) -> completeItem(item-state landed) -> syncPostLanding` race on a mirrored `item-design-*` item transitioning to `stage: DECIDED` and asserting the item ends dispatchable (`state=in-queue`, `seat=plan`, `ActionDispatch` on `seat=plan`) ([Section 2.4](./post-land-sync-design-promotion.md#24-regression-test-coverage-d-pls3), [`D-PLS3`](./post-land-sync-design-promotion.md#D-PLS3)). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^TestPostLandingSyncDoesNotClobberDesignToPlanPromotion$' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** When a design-seat run lands a commit that transitions a mirrored `item-design-*` doc to `stage: DECIDED`, `Loop.syncPostLanding` clears `l.syncedSHA` under `l.actors.SyncMu` before calling `l.refreshDocuments`, so a concurrent earlier sync at `trunkAfter` cannot prevent post-land reconciliation after `item-state landed`, leaving the item in `state=in-queue` with `seat=plan` and immediately dispatchable without a manual `tillr-item sync`.
  - **c2:** `Loop.recoverJudgePublication` invokes `l.syncPostLanding(ctx, published, published.Judge.Options.Landed, result)` after `recordLandedJudge` so crash-recovered judge landings reconcile design docs identically to `Loop.landCandidate`.
  - **c3:** `TestPostLandingSyncDoesNotClobberDesignToPlanPromotion` in `tools/tillr-drain/drain/sync_post_landing_race_test.go` reproduces the `land.landing -> sync(in-queue, seat=plan) -> item-state(landed) -> syncPostLanding` race on a mirrored design item transitioning to `stage: DECIDED` and asserts the item ends in `state=in-queue` with `seat=plan` and dispatches on `seat=plan`.
  - **c4:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`, the new targeted regression test, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` all pass cleanly.
