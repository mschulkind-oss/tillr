---
title: "Invalidate stale pre-amendment failed build donors on trunk updates - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-24
planning-actions: none
depends-on:
  - invalidate-stale-donor-on-trunk-update.md
summary: "Finish applying the existing deterministic stale-donor predicate to planner carry-over choices and staging, while preserving explicit operator retries, historical run pins, exempt dispatches, independently current donors, and lookup errors as errors."
---

# Invalidate stale pre-amendment failed build donors on trunk updates - implementation plan

**Design:** [`invalidate-stale-donor-on-trunk-update.md`](./invalidate-stale-donor-on-trunk-update.md)

**Tree surveyed at:** `91e69daa9f8993ab85c4a6c8056c3f832db6d0e8` (2026-12-22)

The design's detection foundation is already on this HEAD in `b5df01ddc0242ba10e758e9ac10bedb0e78f906a`: `lanepool.DonorPredatesTrunkUpdate`, the strict `treeEntryAt` probe, raw blob comparison, the branch-mode carve-out, focused helper tests, and `RetryCandidate.Origin` with all planner call sites classified. The remaining gap is consumption of that proof. Planner and staging paths still attach or restore stale donors, and `LaneStager.Stage` still resolves an item pin directly without a pre-proved verdict.

## Ground truth on HEAD

- **Detection is built, but not integrated.** [`tools/tillr-drain/internal/lanepool/lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go) implements the ordered answer, rewrite-call, `body_ref`, `design_doc`, and companion-plan checks from `D-ISD2`. Callers outside the lanepool package are absent, so every automatic carry-forward surface must invoke it.
- **Retry origin is built.** `RetryCandidate.Origin` and the `operator`/`automatic` constants are present in the planner types. `plan.go` stamps all three `operatorRetryCandidate` call sites and the automatic `retryCandidate` call site; the origin must now control exemption rather than merely travel with the decision.
- **Planner carry-over remains unconditional.** `internal/planner/plan.go` still retains answered-conflict objector graphs, returned worker sessions, automatic retry candidates and `SplitDonor` without proving whether their bases predate a relevant trunk update.
- **Staging interleaves source selection with mutation.** `drain/loop.go` still assigns the carried head, may reset a warm lane, and applies preserved work while constructing a `StageSpec`. A later lookup error can therefore arrive after earlier state changed. The item pin is independently resolved again in `drain/stage.go` on cold or collected non-pool lanes.
- **Preserved-work selection has two newer contracts to preserve.** `Loop.preservedWorkForDecision` now redirects a rejecting read-only `prevRun` to the newest eligible earlier code-producing donor, and `Loop.operatorRetryDonor` now selects the newest eligible preserved donor for an in-scope `operator-retry` without an available kept candidate. Those live selectors and their no-older-fallback behavior must be represented in the phase-1 table rather than bypassed or re-read during phase 2.
- **Architecture and mirror constraints apply.** Put reusable staging proof/verdict logic under `tools/tillr-drain/internal/` if it would otherwise add a domain file to `drain/`. Do not enlarge `struct Loop` to hold per-decision scratch state. Mirror every changed `tools/tillr-drain/` source or test with `just pack-sync` in the task that changes it.

## Delivery boundaries

- Treat `D-ISD1`'s build-attempt gate as the first operation on every planner and staging surface. Raised conflicts, continued design sessions, split/rewrite/filing-read dispatches, `left_undone` candidates, and available operator-origin retries are unchanged and perform no new staleness lookup.
- Never infer stale from a lookup error. A planner error escapes before an affected pass drops, deletes, resets or retains an unproved donor. A staging phase-1 error escapes before changing a ref, lane, spec or worktree.
- Prove each donor independently. A stale carried head never authorizes deletion of a different pin, reset of a lane holding another commit, or suppression of a current preserved-work record.
- Preserve `refs/tillr/runs/<run_id>` and every preserved-work record/ref. This work invalidates only automatic carry-forward and, after a positive proof, the active `refs/tillr/items/<item_id>` pin.
- Recheck a split donor and every other carried source at staging because trunk may move after planning. Planner invalidation is an early optimization, not the staging proof.
- Use exact phase-1 commit SHAs in phase 2. No staleness ref-name, preserved-work store read, trunk-tip read, or item-pin probe runs after the first mutation for an in-scope decision.
- On preserved work, reduce to the last unpruned record per `RunID` before filtering; exclude read-only producers without trying to resolve their missing refs; never substitute an older record when the selected current path is `no-ref` or `stale`.
- Phase 1 is a lookup barrier, not an atomic transaction for all of staging. Phase-2 application changes execute from proved verdicts; if an `update-ref`, reset, checkout or preserved-work replay later errors, already completed phase-2 changes are not rolled back, the error is returned, and the next pass must prove again.

## Tasks

### Task isd1: Apply stale-donor proofs to planner carry-over

Add a planner hook beside retry-candidate handling in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and return its `(bool, error)` result through the existing `planItems` error path. At each automatic build-attempt surface, apply the `D-ISD1` scope gate before lookup, exempt an available `RetryOriginOperator` candidate as a whole, and call `lanepool.DonorPredatesTrunkUpdate` against the current trunk tip:

1. On the automatic-return `retryCandidate` result, stamp automatic origin as today, then clear the candidate and record the exact stale head on the decision only for `(true, nil)`.
2. Before retaining an answered-conflict objector graph, prove the base/head pair selected by the design (`LastTakeInSHA`, then recorded fallbacks; design-branch head or objector head). A stale result starts at workflow stage 0 without retained objector graph/session/base and records the stale objector head.
3. Before retaining a returned `WorkerSession`, prove `BaseSHA`/`HeadSHA`; a stale result clears the session continuation and its `SessionTurn`/resumed graph and records the exact stale head.
4. Before attaching a `SplitDonor`, prove `donor.BaseSHA`/`donor.SHA`. A stale donor is not attached; current donors retain the existing whole-donor behavior.

Add the smallest planner metadata needed to carry two facts into staging: that a donor was positively invalidated, and its exact planner-proved stale head. Keep `RetryCandidate`, `keptPieceCandidate`, and `operatorRetryCandidate` themselves unchanged. Preserve origin through compact decision copies. Return every lookup error without silently keeping or dropping the candidate.

Write focused planner regressions under `tools/tillr-drain/internal/planner/`: automatic versus operator origin at every dispatch, stale/current automatic retry candidates, answered-conflict and worker-session invalidation, split-donor invalidation, unrelated trunk/isolated sibling non-triggers, and all scope-gate exemptions. Include an available operator candidate retaining its graph without running the new proof and an empty-origin candidate remaining invalid for staging rather than being guessed as automatic.

- **After:** none
- **Seat:** `build`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every automatic planner carry-over listed above is proved per donor; only `(true, nil)` drops it, and a helper error escapes without mutation.
  - **c2:** Available operator-origin retry decisions are exempt as a whole, while automatic-origin decisions are eligible and a missing origin is not silently classified.
  - **c3:** Raised conflict, continued design, split/rewrite/filing-read, and `left_undone` planner paths perform no stale-donor proof and retain their existing behavior.
  - **c4:** Stale split, automatic-return, answered-objector, and worker-session donors start from workflow stage 0/current trunk, while current and unrelated donors retain existing reuse.

- **Verify:** `go -C tools/tillr-drain test -timeout 90s ./internal/planner -run '^Test(StaleDonor|RetryCandidateOrigin|.*Donor.*)$'`; `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`; `just pack-sync`; `go run -C tools/tillr ./cmd/pack-sync-check`; `git diff --check`.

### Task isd2: Prove all staging verdicts before applying them

Implement the two-phase staging contract in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) and [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go). Keep per-decision proof tables and pin verdicts in dispatch data passed to staging, not on `Loop`. The build-attempt scope gate and operator exemption run before the first proof. An available retry candidate with empty `Origin` is an error.

**Phase 1, lookup only:** re-read trunk at the staging point and compute a verdict for every possible carried head (including a re-proved split donor), the item pin, the existing lane `HEAD`, and each eligible preserved-work input. Resolve pin existence with exact `git for-each-ref` and pin commit separately with `^{commit}`. Prove an independent pin or lane by its merge base with staging trunk. Read preserved work once inside one `ReadTx`, reduce it to the last unpruned record per `RunID` before testing item, ref, repository, or read-only status, and classify read-only runs. For an in-scope read-only `prevRun`, do not resolve that run's own missing ref; bind `ReadOnlyFallbackRunID` to the newest eligible code-producing donor for the item/repository. For an in-scope `operator-retry` without an available operator-origin candidate, bind the single newest eligible donor plus its exact replay `tip` (`l.trunkRef()` on a non-fork lane, the fork base on a fork lane) and prove `Ref`/`IndexRef` against that `tip`; an available operator-origin candidate remains wholly exempt. Populate a table holding `ByRunID`, `ReadOnlyRuns`, `ReadOnlyFallbackRunID`, and optional `OperatorRetry` state, with resolved `R`/`I`, original record, and verdict (`no-ref`, `current`, or `stale`). A run whose selected record and `RunItem` both name another item has no applicable entry. Any store, ref, object or Git failure returns before changing a ref, lane, spec or worktree.

**Phase 2, apply independently proved verdicts:** For a carried head proved stale at either planning or staging, clear `spec.KeptHeadSHA`, clear `spec.KeptItemBaseSHA`, and set `spec.Continue = false`; do not install the stale split donor and do not restore `conflict.ObjectorSessionID`. Record the exact planner/staging-proved stale head on `StageSpec`. Consume preserved work only from the phase-1 table: redirect a read-only `prevRun` through `ReadOnlyFallbackRunID`; for the operator-retry branch consume its bound `OperatorRetry` donor and `tip` without calling the selectors or re-resolving trunk/refs. A current entry is applied from bound `R`/`I` while preserving the original ref label in carried/conflict facts; `no-ref` and `stale` apply nothing, never fall back to an older record, and leave records/refs intact. Delete only a positively stale item pin with the old-value guard; reset only a positively stale existing lane to staging trunk; and hand `LaneStager.Stage` one pin verdict (`absent`, `dropped`, `keep(P)`, or `exempt`). `LaneStager.Stage` and collected-worktree restoration must not probe the item pin again for in-scope verdicts: `dropped`/`absent` starts without that pin, while `keep(P)` restores the proved SHA on a cold non-pool lane and leaves a warm existing lane untouched. `exempt` preserves today's pin resolution exactly. Preserve independently current donors on other surfaces, so bare `HEAD == B` occurs only when no applicable current donor remains.

Phase 2 is deliberately not transactional: a pin deletion or lane reset may already have succeeded when a later checkout, reset, or replay fails. Return that application error; do not roll back the successful change or substitute/fall back to a different donor. The next staging pass re-runs phase 1 from the resulting state. Historical run pins and preserved-work evidence are never deleted by either phase.

Add drain tests for the full required behavior in the design: conflict-answer and direct definition-update staging, stale pin alone, stale carried head with independently current pin, re-proved split donor, phase-1 pin-move/delete identity guarantees, unreadable pins, phase-1 lookup failure after another stale proof, stale/current/bound-SHA preserved work (including `IndexRef` and selector controls), operator/automatic/empty-origin staging, and exempt dispatches through raised-conflict, continuation and `left_undone` paths. Preserve the two newer selectors explicitly: test a read-only `prevRun` both with an unresolvable live record and with its record pruned/absent, proving phase 1 skips that ref and phase 2 applies the newest eligible code-producing fallback; test an in-scope operator-retry without an available candidate by proving and binding its newest donor and actual `tip`, then verify a current donor applies by SHA with no second store/trunk/ref read and a stale donor applies nothing with no older fallback. Assert original ref labels survive in carried-preserved/conflict facts. Assert the complete stale-head cleanup: `KeptHeadSHA`, `KeptItemBaseSHA`, and `Continue` are cleared, `ObjectorSessionID` is not restored, and the exact stale head is recorded on `StageSpec`. Assert historical run pins and preserved records remain reachable. Exercise `LaneStager.Stage` directly with and without a supplied verdict so a direct no-verdict caller gets the same strict first-step proof before creating or changing a worktree. Add a phase-2 failure test showing that an already completed proved pin deletion or lane reset is not rolled back and the later application error is returned.

- **After:** isd1
- **Seat:** `build`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every carried head, item pin, existing lane and applicable preserved-work input is positively proved before phase 2 changes anything; a phase-1 lookup error leaves all of them unchanged for that pass and surfaces as an error.
  - **c2:** Stale carried heads, stale active item pins and stale lanes are dropped/reset only after their own proof. Applying a stale planner/staging donor clears `KeptHeadSHA`, `KeptItemBaseSHA` and `Continue`, suppresses `ObjectorSessionID` restoration, and records the exact stale head; run pins and preserved evidence remain reachable, and independently current donors remain restored.
  - **c3:** Preserved work is selected once by the live per-`RunID`, read-only-fallback, and operator-retry rules, then bound to phase-1 replay SHAs and (for operator-retry) the exact replay `tip`; phase 2 performs no preserved-work store read or trunk/ref re-resolution, `no-ref`/`stale` never falls back to an older record, and original ref labels plus stale evidence remain intact.
  - **c4:** In-scope `LaneStager.Stage` decisions use the handed pin verdict without re-probing the ref; exempt decisions keep old pin behavior, and no-verdict direct callers prove before any creation/change.
  - **c5:** A phase-2 application error is returned after the successful proved mutations that preceded it; there is no rollback, and a later pass re-proves from the resulting state.
  - **c6:** Scope-gate dispatches and available operator-origin candidate decisions perform no new proof or mutation; operator-retries without such a candidate use the bound preserved-donor path, automatic and empty-origin decisions differ as designed, and the focused behavior, architecture and pack parity checks pass.

- **Verify:** `go -C tools/tillr-drain test -timeout 120s ./drain -run '^Test(StaleDonor|.*Stale.*Donor|.*Donor.*Staging|.*PreservedWork.*Donor|.*Pin.*Verdict|.*RetryOrigin.*)$'`; `go -C tools/tillr-drain test -timeout 60s ./internal/lanepool -run '^Test(DonorPredatesTrunkUpdate|TreeEntryAt|Donor.*)$'`; `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`; `just pack-sync`; `go run -C tools/tillr ./cmd/pack-sync-check`; `git diff --check`.

## Correction: a continued lane with an absent pin (2026-12-24)

This correction comes from a filed request, and it is not built yet. Task `isd2` says `dropped` and `absent` both start without the pin. The code follows the design's earlier `absent` rule instead: `LaneStager.restoreSourcePin` returns "no item pin ref recorded", and the item is held as `stage-failed`. The design now settles the clean start; read "Why an absent pin starts clean" and the `absent` bullet in [Section 5](./invalidate-stale-donor-on-trunk-update.md#5-invalidating-stale-carry-over-across-planner-and-staging-d-isd3).

- **Change:** in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), send `absent` through the clean start that `restoreCollectedWorktree` already has for `dropped`, and set the item base to the start commit when that start is `spec.BaseSHA`. Keep the missing-pin error when there is no commit to start from, and on a lane that delivers to a fork. In [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), carry the fork fact from `Loop.laneForkTarget` on the `StageSpec`.
- **Leave alone:** the `exempt` path, the `keep` path, the ref sweep and worktree collection.
- **Tests:** Test 13 in the design's [Section 6](./invalidate-stale-donor-on-trunk-update.md#6-invariants-pack-mirror-and-verification-d-isd4), including the two existing tests it names that hold the old rule.
- **The recorded hold:** needs no code. `Loop.appendItemFaultTx` files the defect request and makes it the hold's clearing item, and `Loop.clearLandedItemFaults` clears the hold once that item lands.
- **Verify:** `go -C tools/tillr-drain test -timeout 120s ./drain -run '^Test(RestoreSourcePin|WorktreeRestore|StaleDonor|.*Pin.*Verdict|.*Absent.*Pin).*$'`; `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`; `just pack-sync`; `go run -C tools/tillr ./cmd/pack-sync-check`; `git diff --check`.

## Plan verification

The implementation seats should run only the targeted patterns above while iterating. In addition, `isd2` must name and run these non-regression handoff checks from `D-ISD4` before it is considered complete:

- Existing conflict-answer restage coverage: `go -C tools/tillr-drain test -timeout 120s ./drain -run '^(TestConflictAnswerRestageAfterTrunkObstacleDoesNotRestoreStaleObjectorWork|TestConflictAnswerWithNoObjectorCommitsStagesOnMovedTrunkTipAndLands|TestConflictAnswerAfterTrunkObstacleReturnSkipsOnlyStaleObjectorHead|TestConflictAnswerAfterLandingConflictRefusalStagesOnTrunkTip)$'`.
- Existing trunk-mode stale-objector coverage: `go -C tools/tillr-drain test -timeout 120s ./drain -run '^TestConflictFixIgnoresStaleObjectorHeadWhenAnswerRanOnMain$'`.
- Existing `D-RA5` amendment/deferral coverage: `go -C tools/tillr-drain test -timeout 120s ./drain -run '^(TestWorkerAndVerifierBriefsRenderAmendmentAboveSavedWords|TestJudgeCandidatePassesAmendmentIDAndRejudgesOnAmendmentStale|TestLeftUndoneRoutesToDesignBeforeVerifyAndSettles)$'` and `go -C tools/tillr-drain test -timeout 60s ./internal/amendment -run '^TestReadAmendedSplitCallsForPlanner$'`.
- Landed preserved-work non-regressions: `go -C tools/tillr-drain test -timeout 120s ./drain -run '^(TestPreservedWorkForDecisionFallsBackFromRejectingReview|TestPreservedWorkForDecisionLooksUpNamedRunIDAlone|TestLatestPreservedDonorForRetrySelectsNewestEligible|TestOperatorRetryCarriesNewestDonorOntoTrunkTip|TestOperatorRetryConflictRollsBackWithoutFallback|TestOperatorRetryMissingPreservedRefHolds|TestOperatorRetryDonorIsNewestPerRun)$'`. Extend or pair these with the new phase-1 table cases so the live read-only fallback and operator-retry behavior is preserved through stale-donor integration, rather than only testing the old direct-selector paths.
- `D-JL38` operator retry through `keptPieceCandidate`, including a `RefusalFence` refusal of a later writing piece: `go -C tools/tillr-drain test -timeout 120s ./drain -run '^TestRetriedLastPieceStartsFromKeptPieces$'`. Extend that scenario if necessary so it lands a trunk update after the refusal and proves the kept pieces are still restored and replayed; the general case must not accidentally route through stale-donor invalidation.

Each seat must run `git diff --check`, inspect that every mirrored `tools/tillr-drain/` change matches its source, and run the named architecture check after touching the drain. The whole repository/module regression set remains for the landing gate; do not add a whole-suite wrapper to either task.
