---
title: "C1: Evidence for 18 historical reliability incidents"
date: 2026-12-14
tags: [tillr, correctness, testing]
---

# C1: Evidence for 18 historical reliability incidents

The [campaign](./reliability-campaign.md#c1-historical-replay-adversarial-exploration-and-proof-audit)
tracks **nine structural exclusions, six recoveries and three detections**. These provisional
classifications describe the first effective safeguard for each original failure. A structural
exclusion rules out that outcome only on the stated path and assumptions. Recovery repairs or
works around a state that can still arise. Detection recognizes a condition and withholds an
unsafe action. Follow-up tests do not add incidents or establish safety on other schedules.

## Proof matrix

Each fix identifies the historical failure, not the revision tested. Follow the incident link
for the assumptions, permanent tests and limits of each claim.

| Priority | Fix | Historical failure | Class | Earliest enforcement and required outcome |
| --- | --- | --- | --- | --- |
| 1 | `04e7f4a97` | [Old objection returned after landing](#old-objection) | Recovery | Close the superseded conflict on landing or clean review; filter stale rows before routing. |
| 1 | `732e5d916` | [Reap made release fault](#lost-claim) | Recovery | Recheck the claim before reset and receipt; spare the successor lease. |
| 1 | `32cceb6d2` | [Planner combined incompatible reads](#mixed-snapshot) | Structural | Read item and examination history in one snapshot. |
| 1 | `7573d66b9` | [Recovery retired an active landing](#premature-retirement) | Detection | Exclude pending examinations and locally active workers before retiring an item. |
| 1 | `4dc4348b4` | [Rebase left judgment on an old head](#saved-judgment) | Detection | Record the original head at rebase; reject unrelated judgments at binding. |
| 1 | `708eb7b2a` | [Restored pin failed gate ancestry](#off-base-pin) | Recovery | Replay at staging; repair or divert a divergent candidate before gating. |
| 2 | `815611c8c` | [Child outlived its worker](#surviving-child) | Detection | Check for children before offering the lane; keep siblings available. |
| 2 | `bff39c6ff` | [Detached rebase hid branch ownership](#hidden-branch) | Structural | Exclude observed checkout and rebase owners from branch deletion. |
| 2 | `8f4d82779` | [Interrupted checkout left a lock](#initializing-lock) | Recovery | Unlock abandoned initialization before recreation; leave other locks alone. |
| 2 | `06a2d18ab` | [One held branch stopped startup](#held-branch) | Structural | Remove held lanes individually; refuse an entirely held pool. |
| 2 | `b69b4bc24` | [Full pool stalled staging under lock](#full-pool) | Recovery | Bound acquisition and fall back to dedicated staging. |
| 2 | `60e06b7ec` | [Redundant patch stopped replay](#empty-pick) | Structural | Drop newly empty picks without losing subsequent work. |
| 2 | `958e0c613` | [Moving trunk blocked a clean revert](#concurrent-revert) | Structural | Let the lander try the gated inverse despite tip movement. |
| 2 | `ed4fcd023` | [Idle completion missed cleanup](#missed-wake) | Structural | Signal the collector on successful eligible handoff. |
| 2 | `3dfc26640` | [Sealed shims prevented removal](#sealed-shims) | Recovery | Repair directory permissions on denial and retry deletion. |
| 3 | `fc8ed3947` | [Fixer cancellation lacked proof](#fixer-proof) | Structural | Append proof and change state in one transaction. |
| 3 | `0484d5620` | [Valid classification restarted unread](#missing-footer) | Structural | Validate declared output before treating a missing footer as unread. |
| 3 | `0d16d0f04` | [Stale stop overrode heartbeat](#stale-stop) | Structural | Suppress obsolete stop fields when building a fresh snapshot. |

## How to audit the results

**2026-12-14.** The original review used `780c3ef6f`. At `6b655253d`,
`git merge-base --is-ancestor FIX HEAD` succeeded for all 18 fixes. Inspection with
`git diff 780c3ef6f HEAD -- tools/tillr-drain tools/tillr-view` and
`git grep -n 'func Test' HEAD -- tools/tillr-drain tools/tillr-view` located the current
checks and tests, including the later changes noted below. This was a source check, not a new
Go run. Inspect a historical change with `git show FIX -- tools`.

These command forms select the focused tests from the December 14 audit.
Use the linked test name or names joined by `|` for `names`. From `tools/tillr-drain`,
`pkg` is `./drain` unless the link points into `./internal/planner`, `./internal/boundary`
or `./internal/lanepool`. For the view tests use `.` from `tools/tillr-view`.

```sh
GOMAXPROCS=1 go test -count=1 -v "$pkg" -run "^($names)$"
GOMAXPROCS=1 go test -count=1 -v -overlay="$overlay" "$pkg" -run "^($names)$"
```

The second form substitutes a copy of one source file with the named defense changed.
Run the first form again without the overlay to check restoration. **Killed** means a test
failed for the expected reason; **survived** means the selected tests still passed. A source
review identifies what the test asserts, not a passing run. Follow-up revisions identify the
landed tests; where only outcomes survive, the exact run revision or flags are unknown.

## Priority 1: Ownership and decisions

### Old objection

In [`clearSupersededPostGateConflict`](../../tools/tillr-drain/drain/judge_landing.go), the loop rereads the item in a write transaction and
records closed/build unless the clearing attempt is known to be older. For stale open
`post-gate-*` rows, [`PostGateConflictSuperseded`](../../tools/tillr-drain/internal/planner/post_gate_conflict.go) needs a same-item landing, excluding a known
same run. It accepts a landing after the first raise or a greater parsed attempt. Missing
landing schema defeats detection; a first raise after success needs comparable attempts.

[`TestPostGateSupersededConflictClearedOnLanding`](../../tools/tillr-drain/drain/post_gate_review_routing_test.go) passed before and after mutation. Bypassing
landing cleanup or clean-review cleanup independently failed the corresponding persisted
state check. Removing the design filter, planner filter or blocked-to-ready projection
individually failed the stale-row case. **Three survived:** disabling sequence or attempt
comparison, or replacing `MIN(seq)` with `MAX(seq)`. Attempt 4 followed attempt 3 and the
only raise preceded the landing, so either comparison sufficed.

The 2026-12-14 follow-up ran each surviving mutation separately from `tools/tillr-drain`:

```sh
go test -count=1 -v ./internal/planner -run '^TestPostGateConflictSuperseded' -overlay="$overlay"
```

All three recorded runs exited 1. [`TestPostGateConflictSuperseded`](../../tools/tillr-drain/internal/planner/post_gate_conflict_test.go)
passed each time. The failures below came from [`TestPostGateConflictSupersededEvidence`](../../tools/tillr-drain/internal/planner/post_gate_conflict_test.go)
(landed in `c661b8311`). The run log did not identify the exact checkout. These are recorded
results, not an independent rerun.

| Change to `PostGateConflictSuperseded` | Failed subtests |
| --- | --- |
| Disable sequence comparison | `sequence_only`, `same_conflict_raised_again` |
| Disable attempt comparison | `attempt_only` |
| Replace `MIN(seq)` with `MAX(seq)` | `same_conflict_raised_again` |

The controls for another item's landing and a new objection passed each time. These are
constructed histories, not evidence that a live producer can issue the late write.

### Lost claim

[`claimCandidateRelease`](../../tools/tillr-drain/drain/held_lane.go) checks candidate and lane. `candidateReleaseOwned` rechecks the
pending owner and lease (matching run, null expiry) in each write.
If the reset-intent transaction detects a lost claim, the loop skips the reset. The run-start
lock spans the Git operation between transactions. Only desk removal also takes the worktree
registry lock. If the final check detects claim loss after a successful reset, the loop records
the result and calls `ReleaseLaneByRun` with the original run ID.

[`TestCandidateReleaseAfterExaminationEndedAndReapDoesNotFaultWithCode4`](../../tools/tillr-drain/drain/examination_release_test.go) passed, as did
[`TestIdleReleaseCannotResetAClaimedExaminer`](../../tools/tillr-drain/drain/held_lane_safety_test.go). Restoring a fatal claim-loss error separately at
reset intent and final receipt **survived** the original reap-before-release test. A probe
without an item fence missed the hook and was invalid. With the fence, reaping just before
intent exposed the error; restoring the defense passed.

[`TestCandidateReleaseLosesClaimBeforeResetIntent`](../../tools/tillr-drain/drain/examination_release_test.go) (`e637e704b`) and
[`TestCandidateReleaseLosesClaimAfterReset`](../../tools/tillr-drain/drain/examination_release_test.go) (`ef5dca8ad`) each killed only the corresponding
mutation. The latter checks that a lease held by a different run after the reset survives
the original run's receipt. It does not cover every ownership change between the two checks.
All five focused tests,
including [`TestInterruptedHeldReleaseFinishesFromIntentAfterHoldCleared`](../../tools/tillr-drain/drain/held_lane_recovery_test.go),
passed intact. The release assertions do not measure a CLI exit code.

### Mixed snapshot

[`planWithDetailsWith`](../../tools/tillr-drain/internal/planner/plan.go) reads items, open runs, pending history and blocked waits inside one
read transaction. This assumes coherent cached or supplied details. Later dispatch is separate:
[`applyPlanRecorded`](../../tools/tillr-drain/drain/pass.go) checks the input version and applicable blocked wait under the writer.

[`TestPlannerDoesNotDispatchAcrossRepeatedEndingExamination`](../../tools/tillr-drain/drain/worker_ruling_test.go) passed. Splitting the transaction
before pending history let examination finish between reads and produced a dispatch plan
across an owner hold. Restoration passed. That failure was a decision, not a committed lease.
[`TestDispatchCannotClaimAnOwnerHoldRecordedBeforeVersioning`](../../tools/tillr-drain/drain/worker_ruling_test.go) separately passed with neither
dispatch nor lease after stale application.

### Premature retirement

[`findUnreconciledLandedItems`](../../tools/tillr-drain/drain/terminal_item.go) skips candidates awaiting examination. Since `0e21fcd9b`, a
candidate newer than the last examination still waits even when resume reused a run ID.
[`TestResumeRestartAfterLandingReceipt`](../../tools/tillr-drain/drain/resume_settlement_test.go) checks one publication and receipt across restart and
reaping, then one verdict (source review).

Before opening the recovery writer, `reconcileLandedItems` also drops runs that `isActive`
finds in local worker registries. [`TestAStagingFailureBacksOffAndTheLoopKeepsTrying`](../../tools/tillr-drain/drain/stage_test.go) passed
unmodified: reconciliation between receipt and verdict left exactly one verdict. No mutation
was repeated. This depends on registration through verdict; the filter is neither a durable
verdict requirement nor an atomic ownership check across processes.

### Saved judgment

[Landing principle 18](../design/landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)
replaces the historical demand to judge again. [`preRebaseRepairedTrunk`](../../tools/tillr-drain/drain/trunk_repair.go) saves the old head.
For a head-based receipt, [`bindSavedJudge`](../../tools/tillr-drain/drain/judge.go) checks item and request, then requires a matching
head or matching `RebasedFromHead` and tree-preserving replay from a known or inferred base.
The digest path compares evaluated digests instead. This covers a loop-owned clean rebase,
not semantic equivalence of arbitrary edits.

Despite its name, [`TestPreRebaseRepairedTrunkRejudgesWorkflowCandidateBeforeGate`](../../tools/tillr-drain/drain/trunk_repair_test.go) expects one
judgment on the original head, one gate on the repaired base and one verdict. Clearing only
`RebasedFromHead` stopped before gate with `judge-unreadable`.
[`TestPreRebaseRepairedTrunkStillHoldsUnrelatedSavedJudgment`](../../tools/tillr-drain/drain/trunk_repair_test.go) still held the unrelated head.
Both passed before mutation and after restoration.

### Off-base pin

[`replayPinOntoBase`](../../tools/tillr-drain/drain/stage.go) tries a rebase from the fork and can restore the pin on failure. Bypassing
it failed [`TestReplayPinOntoBaseMovesPinOntoRecordedBase`](../../tools/tillr-drain/drain/trunk_repair_test.go) and
[`TestStageReplaysCollectedPinOntoRecordedBase`](../../tools/tillr-drain/drain/trunk_repair_test.go): both continuation and plan-step restores kept
the old pin. These tests stop before the gate.

On ordinary admission [`replayOffBaseCandidate`](../../tools/tillr-drain/drain/trunk_repair.go) checks ancestry, rebases onto the recorded
base or routes unmerged paths to conflict repair. Bypassing just this step failed
[`TestReplayOffBaseCandidateReplaysOntoRecordedBase`](../../tools/tillr-drain/drain/trunk_repair_test.go) on ancestry and
[`TestReplayOffBaseCandidateConflictRoutesToConflictFix`](../../tools/tillr-drain/drain/trunk_repair_test.go) by landing in the fixture instead of
restoring the head with zero gates. [`TestReplayOffBaseCandidateLeavesDescendantAlone`](../../tools/tillr-drain/drain/trunk_repair_test.go) passed.
Both groups passed intact and restored. Reattachment or missing checkout, head or base can
bypass this check. It assumes stable checkout and successful Git operations.

## Priority 2: Lane and Git resources

The child check belongs to Tillr Core. The Git-landing charter covers branch ownership,
registration, preserved work and reverts. The other four cases test how scheduling or cleanup
interacts with Git and the filesystem.

### Surviving child

After release and before offers, [`recheckLaneChildren`](../../tools/tillr-drain/drain/procguard_bridge.go) takes lanes with visible, attributable
survivors out of rotation. Source review: [`TestEndedRunChildrenHoldOnlyTheirLaneDirectory`](../../tools/tillr-drain/drain/lane_children_test.go)
uses a real child and a free sibling; [`TestHookDefinitionPassHoldsEndedRunChildren`](../../tools/tillr-drain/drain/lane_children_test.go) covers
non-Git operation. A scan cannot fence access by a missed or later holder. The fixture does
not demonstrate a corrupt write.

### Hidden branch

[`checkedOutBranches`](../../tools/tillr-drain/internal/lanepool/refs.go) checks both rebase backends' `head-name` files and rereads HEAD for a
detached checkout. `recheckLaneBranches` filters pending deletes again. Source review:
[`TestRefSweepKeepsRebasingLaneAndCollectsAbandonedBranch`](../../tools/tillr-drain/drain/refs_test.go) covers merge and apply rebases,
abort and unrelated deletion. [`TestRefSweepRechecksCheckoutBeforeDeletingUnchangedBranch`](../../tools/tillr-drain/drain/refs_test.go)
adds a checkout after planning. This needs readable Git metadata and stable ownership from
final observation through deletion; a new checkout is not atomically excluded.

### Initializing lock

A cancelled detached add led to Git exit 128 in a subsequent loop test. Under caller-held
registry serialization, [`ReleaseAbandonedRegistration`](../../tools/tillr-drain/internal/boundary/abandoned_registration.go) checks the lock reason and visible
worktree holders before unlocking. It depends on process visibility and path matching.
[`TestRollingRecoversAnInitializingLockedDetachedWorktree`](../../tools/tillr-drain/drain/rolling_test.go) now checks the rolling tip, which
alone cannot establish that the old registration was unlocked.

The boundary trio passed intact and restored. Removing the unlock left the registration
locked in [`TestAnAbandonedInitializingLockIsReleased`](../../tools/tillr-drain/internal/boundary/abandoned_registration_test.go). [`TestAnInitializingLockALiveProcessHoldsIsLeftAlone`](../../tools/tillr-drain/internal/boundary/abandoned_registration_test.go)
and [`TestALockWithAnotherReasonIsLeftAlone`](../../tools/tillr-drain/internal/boundary/abandoned_registration_test.go) still passed. These fixtures construct locks;
they do not interrupt a checkout and restart the loop.

### Held branch

At fixed-pool startup [`stageLaneSet`](../../tools/tillr-drain/drain/loop.go) prunes the registry, checks `branchHolder` and removes
only the affected lane from rotation. Startup refuses when the held count covers a nonempty
pool. Source review: [`TestLoopStartsWithABranchHeldLaneOutOfRotation`](../../tools/tillr-drain/drain/startup_held_test.go) uses a real holder and
fixture dispatch; [`TestLoopRefusesStartupWhenEveryLaneBranchIsHeld`](../../tools/tillr-drain/drain/startup_held_test.go) covers total refusal.
This assumes successful registry and condition updates. Item worktrees bypass ordinary
fixed lanes; desks still use this path. Availability here does not rule out starvation.

### Full pool

For a missing worktree, [`ensureWorktreeWithWarmRelease`](../../tools/tillr-drain/drain/stage.go) bounds `WarmPool.Acquire` (default
30 seconds). A local timeout with a live parent permits dedicated creation. Other errors
return. Source review: [`TestLanePoolStageFallsBackWhenPoolFull`](../../tools/tillr-drain/drain/warm_lane_pool_test.go) occupies the sole slot and
checks the dedicated directory. Acquisition must honor cancellation. The test measures
neither a competing lock waiter nor elapsed time; dedicated creation can itself block.

### Empty pick

[`RepoHost.ApplyPreservedWork`](../../tools/tillr-drain/internal/lanepool/preserved.go) passes `--empty=drop` to Git's range cherry-pick. This needs
Git support and applies to picks made redundant by upstream work, not initially empty
commits or real conflicts. [`TestApplyPreservedWorkDropsEmptyAlreadyUpstreamCommits`](../../tools/tillr-drain/internal/lanepool/preserved_guards_test.go) passed,
failed with “previous cherry-pick is now empty” after removing only that flag, then passed
restored (0.581 / 0.522 / 0.448 seconds). The earlier control checked subsequent work,
not an end-to-end staging hold. The resource review did not repeat it.

### Concurrent revert

The inverse must pass the fast gate and every check attributed to the original landing.
If trunk advances during gating, [`revertLanding`](../../tools/tillr-drain/drain/heavy_revert.go)
lets `landWithActions` try a squash only if at least one attributed check still fails on the
advanced trunk. If all pass there, the loop drops the revert. Restoring only the original-tip equality
veto refused the clean case in [`TestHeavyRevertsOntoAdvancedTrunkWhenClean`](../../tools/tillr-drain/drain/heavy_moved_red_test.go) and hid the genuine
squash conflict in [`TestHeavyRevertConflictOnAdvancedTrunkFilesTheFixer`](../../tools/tillr-drain/drain/heavy_moved_red_test.go). Both passed intact
and restored. The clean case checks parent, unrelated work, landing row and green pointer
when trunk moves during gating, not progress under continuous change.

### Missed wake

When idle wait consumes a completion, [`finishRunStep`](../../tools/tillr-drain/drain/completion_handoff.go) calls `signalCompletionGC` on success
without a stop. This signals garbage collection for landing with item worktrees outside
poll-only mode. Source review: [`TestWaitForTriggerWakesGCAfterLandCompletion`](../../tools/tillr-drain/drain/completion_collect_dispatch_test.go) observes the
wake, not durable work. [`TestGCFallbackCollectsAfterMissedLandCompletionWake`](../../tools/tillr-drain/drain/completion_collect_dispatch_test.go) (`925a9400a`)
checked collection after discarding a wake with another lane active; disabling fallback scans
failed it. The collector can skip an unchanged idle store. That schedule remains outside the
result.

### Sealed shims

On permission denial [`RemoveEndedDir`](../../tools/tillr-drain/internal/lanepool/ended_item_lane.go) walks directories without following symlinks, changes
directory modes to `0700` and retries removal. This assumes a stable tree of owned directories
on a filesystem that permits mode changes. Root can mask the denial.

On 2026-12-14 at `780c3ef6f`, the control ran as UID/GID 65534 with zero effective
capabilities. Unlink in a `0555` directory failed until chmod. The commands below use a
traversable temporary directory `d` with a writable `fixture` owned by that identity. The
overlay reduced the default deletion path to one `os.RemoveAll` call.

```sh
# From tools/tillr-drain
export GOMAXPROCS=1
go test -c -overlay="$d/overlay.json" -o "$d/mutant" ./drain
go test -c -o "$d/restored" ./drain
cd drain
for b in mutant restored; do
  setpriv --reuid=65534 --regid=65534 --clear-groups --no-new-privs \
    env HOME="$d/fixture" TMPDIR="$d/fixture" TILLR_DRAIN_SKIP_EAGER_BINS=1 \
    "$d/$b" -test.v -test.run '^TestCollectEndedItemDirRemovesWorktreeScratchAndIdleLaneRow$'
done
```

The first compile timed out at 180 seconds and completed with a 600-second allowance.
[`TestCollectEndedItemDirRemovesWorktreeScratchAndIdleLaneRow`](../../tools/tillr-drain/drain/ended_item_collect_test.go) failed without repair (exit 1):
scratch, durable data and the idle row remained, with no collection event. Restoration passed
(exit 0) and preserved the external symlink target's `0755` mode. This does not measure total
storage reclamation.

## Priority 3: Evidence and presentation

### Fixer proof

[`cancelStaleQueuedFixers`](../../tools/tillr-drain/drain/fixer_resolve.go) rechecks queue state and `fixerKeepsLive` inside `WriteTx`. It
appends `FixerProvedKind` before resolving elsewhere and propagates errors. Assuming atomic
rollback, the operation commits one new proof per cancellation and none for a blocked fixer.
Source review (`git show fc8ed3947 -- tools` and [`TestStaleFixerAutoCancelOnGreenAdvance`](../../tools/tillr-drain/drain/stale_fixer_cancel_test.go)):
the test checks states and counts. The audit did not repeat the prior control. Counts alone
do not verify the proof's commit, lifetime uniqueness or other writers.

### Missing footer

For a non-offered read-only classification with normal exit zero, stable artifacts and no
explicit failure or block, [`completedReadOnlyArtifacts`](../../tools/tillr-drain/drain/workflow.go) checks declared outputs and parses
delivery. `settleNodeFormat` promotes an unreadable footer to done for completed artifacts
and parses delivery again before recording kind and paths.

[`TestClassifyStepWithValidDeliveryAndNoResultLineAdvances`](../../tools/tillr-drain/drain/unread_report_test.go) and
[`TestClassifyStepWithoutDeliveryOrResultLineIsUnreadReport`](../../tools/tillr-drain/drain/unread_report_test.go) passed intact and restored.
Disabling promotion restarted valid work while the absent case passed. Ignoring early parse
errors **survived** both: missing output fails before parsing.
[`TestClassifyStepWithBareStringDeliveryAndNoResultLineIsUnreadReport`](../../tools/tillr-drain/drain/unread_report_test.go) (landed as `0c184cdff`)
killed the early mutation but **survived** removal of late validation.
[`TestPlanDeliveryBareStringReturnsToSameSession`](../../tools/tillr-drain/drain/delivery_parse_return_test.go) caught that late mutation. The invalid case
in [`TestClassifyBudgetExhaustedWithoutValidDeliveryStillUnjudged`](../../tools/tillr-drain/drain/classify_delivery_completion_test.go) also caught the early one.

### Stale stop

On a fresh snapshot [`snapshotBuild`](../../tools/tillr-view/serve.go) clears stop, reason and note for an active session.
For an inactive but unended session, the later of start and refresh must strictly exceed a
positive stop time (falling back to envelope creation). This assumes comparable millisecond
clocks, not generation IDs or cache freshness.

[`TestPulseCrossSurfaceInvariants`](../../tools/tillr-view/pulse_invariants_test.go) passed intact and restored. Disabling timestamp suppression
**survived** because the active flag alone hid the older stop in the HTTP response.
[`TestSnapshotInactiveSessionHidesStopOnlyAfterNewerRefresh`](../../tools/tillr-view/heartbeat_internal_test.go) (`d22c14cd0`) killed it in both
newer-refresh cases; four equal or older controls still passed. This checks the supplied
session and result, not all restart orderings.
