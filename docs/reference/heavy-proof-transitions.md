# heavy_proof

Trunk-proof, green-ref, and per-check watermark lifecycle across tools/tillr/heavy, tools/tillr-drain/heavyrun, and
tools/tillr-drain/drain. Replaces scattered status, watermark, and
proof conditionals with a statically verified transition graph and
compile-time checked Go Handlers/Step router.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> unjudged
    state "running (wait: owner=drain, timeout=30m)" as running
    note right of running
        locks=heavy_lock,heavy_running_lock
    end note
    note right of faulted
        held
    end note
    [*] --> wm_unknown
    [*] --> wm_green
    [*] --> wm_red
    [*] --> green_ref_absent
    [*] --> green_ref_behind
    [*] --> green_ref_at_tip
    [*] --> green_ref_rewritten
    unjudged --> running: begin_proof [CanStartProof] / witness: proof_attempt_started (automatic)
    unjudged --> faulted: begin_proof [HasUnconfirmedCleanup] / witness: cleanup_unconfirmed_recorded (automatic)
    unjudged --> red: begin_proof [ShouldReuseCompletedRed] / witness: completed_red_reused (automatic)
    unjudged --> unjudged: begin_proof [ShouldDeferProofStart] / witness: proof_deferred_lock_or_cadence (automatic)
    running --> green: finish_proof [IsProofRunGreen] / witness: proof_verdict_green (automatic)
    running --> red: finish_proof [IsProofRunRed] / witness: proof_verdict_red (automatic)
    running --> superseded: finish_proof [IsProofRunSuperseded] / witness: proof_cancelled_superseded (automatic)
    running --> faulted: finish_proof [IsProofRunFaulted] / witness: proof_fault_recorded (automatic)
    running --> unknown: finish_proof [IsProofRunUnknown] / witness: proof_verdict_unknown (automatic)
    faulted --> fault_escalated: escalate_fault (automatic)
    unjudged --> status_projected: project_status [IsStatusActiveRunning] / witness: status_running_projected (observation)
    unjudged --> status_projected: project_status [IsStatusRunGreen] / witness: status_green_projected (observation)
    unjudged --> status_projected: project_status [IsStatusRunRed] / witness: status_red_projected (observation)
    unjudged --> status_projected: project_status [IsStatusRunUnknown] / witness: status_unknown_projected (observation)
    unjudged --> status_projected: project_status [IsStatusUnjudged] / witness: status_unjudged_projected (observation)
    wm_unknown --> watermark_evaluated: advance_watermark [IsWatermarkPass] / witness: watermark_proved_green (automatic)
    wm_unknown --> watermark_evaluated: advance_watermark [IsWatermarkFail] / witness: watermark_marked_red (automatic)
    wm_unknown --> watermark_evaluated: advance_watermark [IsWatermarkUnknownOrCarryNoop] / witness: watermark_unknown_evaluated (automatic)
    wm_green --> watermark_evaluated: advance_watermark [IsWatermarkPass] / witness: watermark_proved_green (automatic)
    wm_green --> watermark_evaluated: advance_watermark [CanCarryForwardWatermark] / witness: watermark_carried_forward_no_overlap (automatic)
    wm_green --> watermark_evaluated: advance_watermark [IsWatermarkCarrySkipped] / witness: watermark_carry_skipped (automatic)
    wm_green --> watermark_evaluated: advance_watermark [IsWatermarkFail] / witness: watermark_marked_red (automatic)
    wm_green --> watermark_evaluated: advance_watermark [IsWatermarkUnknown] / witness: watermark_marked_unknown (automatic)
    wm_red --> watermark_evaluated: advance_watermark [IsWatermarkPass] / witness: watermark_repaired_green (automatic)
    wm_red --> watermark_evaluated: advance_watermark [IsWatermarkFail] / witness: watermark_red_retained (automatic)
    wm_red --> watermark_evaluated: advance_watermark [IsWatermarkCarrySkipped] / witness: watermark_red_no_carry (automatic)
    wm_red --> watermark_evaluated: advance_watermark [IsWatermarkUnknown] / witness: watermark_marked_unknown (automatic)
    green_ref_absent --> green_ref_evaluated: evaluate_green_ref [IsGreenCommitEmpty] / witness: green_ref_absent_evaluated (observation)
    green_ref_absent --> green_ref_evaluated: evaluate_green_ref [IsGreenAtTip] / witness: green_ref_at_tip_evaluated (observation)
    green_ref_absent --> green_ref_evaluated: evaluate_green_ref [IsGreenBehindTip] / witness: green_ref_behind_evaluated (observation)
    green_ref_absent --> green_ref_evaluated: evaluate_green_ref [IsGreenRewritten] / witness: green_ref_rewritten_evaluated (observation)
    green_ref_absent --> green_ref_advance_decided: advance_green_ref [CanAdvanceGreenToTip] / witness: green_ref_advanced_to_tip (automatic)
    green_ref_absent --> green_ref_advance_decided: advance_green_ref [CanAdvanceGreenBehindTip] / witness: green_ref_advanced_monotonically (automatic)
    green_ref_absent --> green_ref_advance_decided: advance_green_ref [CannotAdvanceGreenRef] / witness: green_ref_advance_blocked (automatic)
    green_ref_behind --> green_ref_advance_decided: advance_green_ref [CanAdvanceGreenToTip] / witness: green_ref_advanced_to_tip (automatic)
    green_ref_behind --> green_ref_advance_decided: advance_green_ref [CanAdvanceGreenBehindTip] / witness: green_ref_advanced_monotonically (automatic)
    green_ref_behind --> green_ref_advance_decided: advance_green_ref [CannotAdvanceGreenRef] / witness: green_ref_advance_blocked (automatic)
    green_ref_at_tip --> green_ref_advance_decided: advance_green_ref [CannotAdvanceGreenRef] / witness: green_ref_already_at_tip (automatic)
    green_ref_rewritten --> green_ref_advance_decided: advance_green_ref [CannotAdvanceGreenRef] / witness: green_ref_advance_blocked (automatic)
    running --> faulted: timeout (30m)
    green --> [*]
    red --> [*]
    unknown --> [*]
    superseded --> [*]
    fault_escalated --> [*]
    status_projected --> [*]
    watermark_evaluated --> [*]
    green_ref_evaluated --> [*]
    green_ref_advance_decided --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `unjudged` | initial | — | — | This attempt has not yet started or reused a verdict. |
| `running` | wait, locks=heavy_lock,heavy_running_lock | drain | `30m` -> `faulted` | A trunk proof attempt holds heavy.lock and heavy-running.lock while judging the current tip. |
| `green` | terminal | — | — | The trunk proof run passed at the judged tip. |
| `red` | terminal | — | — | The trunk proof run failed on one or more required checks at the judged tip. |
| `unknown` | terminal | — | — | The trunk proof outcome is inconclusive (e.g. CAS refused, tip left trunk, or unavailable check). |
| `superseded` | terminal | — | — | The trunk tip changed before the proof could settle. Old repair receipts do not authorize proof of a different tip. |
| `faulted` | role=fault, held | — | — | The trunk proof attempt failed due to a runner fault, unconfirmed cleanup, or timeout escalation. |
| `wm_unknown` | initial | — | — | Per-check watermark (the persisted per-check verdict record in check-watermarks.json) has no green or red verdict yet, or was marked unknown. |
| `wm_green` | initial | — | — | Per-check watermark is green at GreenCommit, with its effective read scope (the union of declared and observed path patterns the check reads) recorded. |
| `wm_red` | initial | — | — | Per-check watermark is red since RedSinceCommit, with its observed and effective read scope (the path patterns the check reads) recorded. |
| `green_ref_absent` | initial | — | — | refs/tillr/green does not exist yet. |
| `green_ref_behind` | initial | — | — | refs/tillr/green exists and is a strict ancestor of the trunk tip. |
| `green_ref_at_tip` | initial | — | — | refs/tillr/green matches the trunk tip commit. |
| `green_ref_rewritten` | initial | — | — | refs/tillr/green is not an ancestor of the trunk tip because trunk history was rewritten. |
| `fault_escalated` | terminal | — | — | This failed attempt has published the durable heavy-fault alarm. It cannot produce a verdict; any later reproof is a separate attempt. |
| `status_projected` | terminal | — | — | The read-only status request produced its display result without starting a proof. |
| `watermark_evaluated` | terminal | — | — | The watermark calculation returned the next record to its caller. |
| `green_ref_evaluated` | terminal | — | — | The read-only status request evaluated the observed green ref. |
| `green_ref_advance_decided` | terminal | — | — | The advance calculation returned a CAS target or a refusal; the caller performs any CAS. |

## Actors

| Actor | Trigger |
| :--- | :--- |
| `drain` | automatic |
| `view` | observation |

## Transitions

### trunk_proof_lifecycle

Coordinates trunk proof admission, lock/cleanup checks, in-flight execution,
supersession on tip movement, and status projection in heavy-running.json and
heavy.json. Each iteration of HeavyRunner.RunAttempt begins at unjudged,
even after supersession or a change of tip. The runner may reuse a prior
red verdict or defer at an already green tip, but never starts a new
attempt from the previous verdict.

A failed check can admit a repair obligation keyed by the tip and check.
Repairs share the recovery_episodes store, and multiple obligations can
name the same fixer. The drain releases the loop and proof locks before
observing the children on later passes. A committed landing must include
a passing verdict for that check, run, child lifetime, and tree. A changed
tip supersedes the obligations. Only after all obligations for the current
tip have matching receipts does the drain start a fresh full proof at that
tip. The receipts themselves cannot advance the green ref.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `unjudged` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `CanStartProof` | `proof_attempt_started` | `StartProofAttempt` -> `{Proceed, Result, Detail}` | `running` | `drain`, automatic | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `unjudged` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `HasUnconfirmedCleanup` | `cleanup_unconfirmed_recorded` | `RecordCleanupFault` -> `{Proceed, Result, Detail}` | `faulted` | `drain`, automatic | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `unjudged` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `ShouldReuseCompletedRed` | `completed_red_reused` | `ReuseCompletedRed` -> `{Proceed, Result, Detail}` | `red` | `drain`, automatic | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `unjudged` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `ShouldDeferProofStart` | `proof_deferred_lock_or_cadence` | `DeferProofStart` -> `{Proceed, Result, Detail}` | `unjudged` | `drain`, automatic | `(Loop).startHeavy in tools/tillr-drain/drain/heavy_loop.go` |
| `running` | `finish_proof(TipSHA, RunResult, Cancelled, Superseded, RunnerFault, Detail)` | `IsProofRunGreen` | `proof_verdict_green` | `CompleteProofGreen` -> `{Result, ShouldAdvanceGreen}` | `green` | `drain`, automatic | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `running` | `finish_proof(TipSHA, RunResult, Cancelled, Superseded, RunnerFault, Detail)` | `IsProofRunRed` | `proof_verdict_red` | `CompleteProofRed` -> `{Result, ShouldAdvanceGreen}` | `red` | `drain`, automatic | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `running` | `finish_proof(TipSHA, RunResult, Cancelled, Superseded, RunnerFault, Detail)` | `IsProofRunSuperseded` | `proof_cancelled_superseded` | `CompleteProofSuperseded` -> `{Result, ShouldAdvanceGreen}` | `superseded` | `drain`, automatic | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `running` | `finish_proof(TipSHA, RunResult, Cancelled, Superseded, RunnerFault, Detail)` | `IsProofRunFaulted` | `proof_fault_recorded` | `CompleteProofFaulted` -> `{Result, ShouldAdvanceGreen}` | `faulted` | `drain`, automatic | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `running` | `finish_proof(TipSHA, RunResult, Cancelled, Superseded, RunnerFault, Detail)` | `IsProofRunUnknown` | `proof_verdict_unknown` | `CompleteProofUnknown` -> `{Result, ShouldAdvanceGreen}` | `unknown` | `drain`, automatic | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `faulted` | `escalate_fault(TipSHA, Detail)` | — | — | `PublishHeavyFault` | `fault_escalated` | `drain`, automatic | `RecordHeavyFault in tools/tillr-drain/internal/storelog/events.go` |
| `unjudged` | `project_status(ActiveRunning, RunResult, RunDetail, RewriteDetail, RunningTip)` | `IsStatusActiveRunning` | `status_running_projected` | `ProjectRunningStatus` -> `{Result, Detail}` | `status_projected` | `view`, observation | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `unjudged` | `project_status(ActiveRunning, RunResult, RunDetail, RewriteDetail, RunningTip)` | `IsStatusRunGreen` | `status_green_projected` | `ProjectRunStatus` -> `{Result, Detail}` | `status_projected` | `view`, observation | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `unjudged` | `project_status(ActiveRunning, RunResult, RunDetail, RewriteDetail, RunningTip)` | `IsStatusRunRed` | `status_red_projected` | `ProjectRunStatus` -> `{Result, Detail}` | `status_projected` | `view`, observation | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `unjudged` | `project_status(ActiveRunning, RunResult, RunDetail, RewriteDetail, RunningTip)` | `IsStatusRunUnknown` | `status_unknown_projected` | `ProjectRunStatus` -> `{Result, Detail}` | `status_projected` | `view`, observation | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `unjudged` | `project_status(ActiveRunning, RunResult, RunDetail, RewriteDetail, RunningTip)` | `IsStatusUnjudged` | `status_unjudged_projected` | `ProjectUnjudgedStatus` -> `{Result, Detail}` | `status_projected` | `view`, observation | `ReadStatusForBranch in tools/tillr/heavy/status.go` |

**Transition rationale:**
- `faulted` on `escalate_fault` -> `fault_escalated`: Publish the alarm as soon as the attempt fails, without depending on whether a later proof is eligible.

### per_check_watermarks

Pure per-check watermark state transitions for check-watermarks.json,
including pass, fail, unknown, and scope-checked carry-forward (reusing
a prior green watermark at a newer trunk commit when no changed path
since the prior commit overlaps the check's effective read scope).

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `wm_unknown` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkPass` | `watermark_proved_green` | `ApplyWatermarkPass` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_unknown` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkFail` | `watermark_marked_red` | `ApplyWatermarkFail` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_unknown` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkUnknownOrCarryNoop` | `watermark_unknown_evaluated` | `KeepOrMarkWatermarkUnknown` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkPass` | `watermark_proved_green` | `ApplyWatermarkPass` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `CanCarryForwardWatermark` | `watermark_carried_forward_no_overlap` | `CarryForwardWatermark` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkCarrySkipped` | `watermark_carry_skipped` | `KeepPriorWatermark` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkFail` | `watermark_marked_red` | `ApplyWatermarkFail` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkUnknown` | `watermark_marked_unknown` | `ApplyWatermarkUnknown` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_red` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkPass` | `watermark_repaired_green` | `ApplyWatermarkPass` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_red` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkFail` | `watermark_red_retained` | `ApplyWatermarkFail` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_red` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkCarrySkipped` | `watermark_red_no_carry` | `KeepPriorWatermark` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_red` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkUnknown` | `watermark_marked_unknown` | `ApplyWatermarkUnknown` -> `{Next}` | `watermark_evaluated` | `drain`, automatic | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |

### green_ref_lifecycle

Evaluates and monotonically advances refs/tillr/green via compare-and-swap
when all active required heavy checks have proved green commits along
trunk first-parent history.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `green_ref_absent` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenCommitEmpty` | `green_ref_absent_evaluated` | `MarkGreenAbsent` -> `{AtGreen, Detail}` | `green_ref_evaluated` | `view`, observation | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_absent` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenAtTip` | `green_ref_at_tip_evaluated` | `MarkGreenAtTip` -> `{AtGreen, Detail}` | `green_ref_evaluated` | `view`, observation | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_absent` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenBehindTip` | `green_ref_behind_evaluated` | `MarkGreenBehind` -> `{AtGreen, Detail}` | `green_ref_evaluated` | `view`, observation | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_absent` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenRewritten` | `green_ref_rewritten_evaluated` | `MarkGreenRewritten` -> `{AtGreen, Detail}` | `green_ref_evaluated` | `view`, observation | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_absent` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CanAdvanceGreenToTip` | `green_ref_advanced_to_tip` | `AdvanceGreenRef` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_advance_decided` | `drain`, automatic | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_absent` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CanAdvanceGreenBehindTip` | `green_ref_advanced_monotonically` | `AdvanceGreenRef` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_advance_decided` | `drain`, automatic | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_absent` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CannotAdvanceGreenRef` | `green_ref_advance_blocked` | `SkipGreenRefAdvance` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_advance_decided` | `drain`, automatic | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_behind` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CanAdvanceGreenToTip` | `green_ref_advanced_to_tip` | `AdvanceGreenRef` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_advance_decided` | `drain`, automatic | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_behind` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CanAdvanceGreenBehindTip` | `green_ref_advanced_monotonically` | `AdvanceGreenRef` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_advance_decided` | `drain`, automatic | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_behind` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CannotAdvanceGreenRef` | `green_ref_advance_blocked` | `SkipGreenRefAdvance` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_advance_decided` | `drain`, automatic | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_at_tip` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CannotAdvanceGreenRef` | `green_ref_already_at_tip` | `SkipGreenRefAdvance` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_advance_decided` | `drain`, automatic | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_rewritten` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CannotAdvanceGreenRef` | `green_ref_advance_blocked` | `SkipGreenRefAdvance` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_advance_decided` | `drain`, automatic | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
