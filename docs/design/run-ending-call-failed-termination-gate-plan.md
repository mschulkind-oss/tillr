---
title: "Implementation plan: gate run-ending-call-failed holds and watch alerts on run termination"
status: accepted
stage: DECIDED
updated: 2026-12-23
planning-actions: none
depends-on:
  - run-ending-call-failed-termination-gate.md
tags:
  - tillr
  - drain
  - run
  - watch
  - offer-check
  - plan
summary: "Builds the two remaining tillr-drain slices from the termination-gating design: tri-state worker-liveness gating for run-ending-call-failed and suppression of committed-not-ended while an offer check is active or recorded. D-ECF2 is already built."
vantage:
  status-chip: true
---

# Implementation plan: gate `run-ending-call-failed` holds and watch alerts on run termination

**Design:** [`run-ending-call-failed-termination-gate.md`](./run-ending-call-failed-termination-gate.md)

The plan reconciles the remaining work against the current tree at `91cc3d7a2d8b793e5b9fd6a1b9f7724e67e11a9e` on 2026-12-23. [`D-ECF2`](./run-ending-call-failed-termination-gate.md#D-ECF2) is already complete: `run.Apply` records the total and 24-hour refusal counts, the ending record handles commit-only and answered offers, and the watch rule is termination-gated. [`D-ECF1`](./run-ending-call-failed-termination-gate.md#D-ECF1) and [`D-ECF3`](./run-ending-call-failed-termination-gate.md#D-ECF3) remain. There are no open questions; the plan introduces no new policy or event kinds and changes no escalation rule.

## Current-tree traps

- `stuckRunReason` currently receives a marker-derived `offerRetrying` boolean from `liveWorkerRetryingOfferCheck`. That suppresses the hold only while a fresh `offer-check-active.json` marker is visible; it does not implement the design's tri-state process-liveness contract for a worker that remains alive after the marker disappears or for an unobservable/foreign worker. Preserve the marker evidence where useful, but do not let the end state depend on marker presence alone.
- `why` already has process observations through `observeWorkers`, `liveRuns`, and `runFaces`, but it also currently performs an eager `liveRunProcessIDs` call after the first-segment observation. Remove that eager call's bearing on ending-failure decisions: use one lazy, per-call observer that starts only when `stuckRunReason` has seen an ending-call refusal, and reuse its result across rows. A missing store, foreign owner, owner lookup failure, or process-scan failure is unknown liveness and must suppress `run-ending-call-failed`, not fault the whole `why` report or perform repeated scans.
- `ReadCommittedSnapshot` currently treats every build-seat running run as eligible and does not account for offer-check events. `Loop.observeRunCommitted` caches Git observations by lane, so the run-aware offer-check marker probe must not be hidden behind that lane cache.
- The two build tasks are serialized because both update the `tillr-drain` source and its `yolo-packs` mirror. Keep the first task's process-observation changes independently reviewable; the second task then adds committed-state suppression without reopening that liveness contract. Each task runs formatting and pack synchronization and leaves the tree green on its own.

## Tasks

### Task ecf1: Gate `run-ending-call-failed` holds on tri-state worker liveness

Implement [`D-ECF1`](./run-ending-call-failed-termination-gate.md#D-ECF1) in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) and its focused tests. Supply `stuckRunReason` with `(live, known)` for the run being explained. Introduce a small per-call liveness helper that returns the pair from one cached `liveRunProcessIDs` observation, checking both `liveRuns[runID]` and `runFaces[runID]`; do not call it until the event fold found `run.ending-call-failed`. Reuse earlier local observations when available, but never convert a missing or partial observation into a dead result. A missing store, foreign owner, owner lookup failure, or process-scan failure yields `(false, false)`. Return `ReasonRunEndingCallFailed` only for `known && !live`; keep `ReasonRunLive` for `known && live` and for unknown liveness. Preserve the existing `ReasonRunReprompted` and `ReasonRunCommittedNotEnded` paths and keep healthy `why` calls free of an ending-failure process scan. Replace or extend the current marker-only helper coverage with direct tests for live, confirmed-dead, and unknown outcomes, including a killed worker integration case that retains the existing `position=held` behavior and a counter asserting one scan at most per `why` call.

Update the corresponding `tools/tillr-drain` mirror with `just pack-sync` in the same commit and run `just format` before synchronization.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `just format && just pack-sync && go -C tools/tillr-drain test ./drain -run '^(TestWhyDoesNotHoldLiveWorkerRetryingOfferCheckAsEndingFailed|TestWhyShowsStuckRunReasonInPlaceOfRunLive|TestStuckRunReasonUsesTriStateLiveness)$'`
- **Criteria:**
  - **c1:** `stuckRunReason` receives explicit `live` and `known` values and emits `ReasonRunEndingCallFailed` only when an ending-call refusal exists and `known && !live` is true.
  - **c2:** A locally observed live worker, including one whose offer-check marker is no longer present, stays `position=running reason=run-live`; a foreign, missing-store, owner-error, or process-scan-error case stays non-held because liveness is unknown.
  - **c3:** A confirmed dead, unsettled worker still produces `position=held reason=run-ending-call-failed`, while reprompted and committed-not-ended outcomes retain their previous precedence and semantics; targeted tests and formatting/pack synchronization pass.

### Task ecf3: Suppress committed-not-ended during active and recorded offer-check retries

Implement [`D-ECF3`](./run-ending-call-failed-termination-gate.md#D-ECF3) in [`tools/tillr-drain/internal/holdalert/committed.go`](../../tools/tillr-drain/internal/holdalert/committed.go), [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go), and the focused holdalert/loop tests. Add `OfferCheckActive` to `LaneCommitState`. Make `ReadCommittedSnapshot` omit otherwise-eligible live runs that already recorded `run.offer-check` or `run.ending-call-failed`, scoped to `object_type = 'run'` and the live run IDs; retain open `drain.run-committed` entries so planning clears them. Make the lane probe run-aware (pass the live run along with or alongside its lane ID): when that run's durable `offer-check-active.json` exists and is younger than `run.OfferCheckStaleAfter`, set `OfferCheckActive` from a fresh marker stat even if the lane's Git observation came from the cache. `PlanCommittedSnapshot` treats an active marker as ineligible for `active`, which emits `drain.run-committed-cleared` for a previously open run. Runs with no marker and no recorded retry keep the existing 15-minute detector.

Cover marker-active suppression, event-based suppression for both event kinds, clearing an already-open observation, stale-marker eligibility, and an ordinary idle committed run that still opens. Preserve the short read transaction: all Git and marker probes remain outside `ReadCommittedSnapshot`'s SQLite read. Update the `tools/tillr-drain` mirror with `just pack-sync` in the same commit and run `just format` before synchronization.

- **After:** ecf1
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `just format && just pack-sync && go -C tools/tillr-drain test ./internal/holdalert ./drain -run '^(TestPlanCommitted|TestPlanCommitted.*OfferCheck|TestReadCommittedSnapshot.*OfferCheck|TestObserveRunCommitted.*OfferCheck)'`
- **Criteria:**
  - **c1:** `ReadCommittedSnapshot` excludes a live run with any recorded `run.offer-check` or `run.ending-call-failed`, while preserving an open committed alert for the planning pass to clear.
  - **c2:** A fresh marker for the specific run makes `LaneCommitState.OfferCheckActive` true even with cached lane Git state; a stale or absent marker does not suppress the ordinary detector.
  - **c3:** `PlanCommittedSnapshot` emits no `drain.run-committed` during an active or recorded retry, emits `drain.run-committed-cleared` for an existing open observation, leaves the normal clean-commit path unchanged, and keeps probes outside the store transaction; targeted tests and formatting/pack synchronization pass.
