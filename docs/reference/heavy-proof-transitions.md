# heavy_proof

Trunk-proof, green-ref, per-check watermark, and release-mode stabilization
lifecycle across tools/tillr/heavy, tools/tillr-drain/heavyrun, and
tools/tillr-drain/drain. Replaces scattered status, watermark, and
release-mode conditionals with a statically verified transition graph and
compile-time checked Go Handlers/Step router.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> unjudged
    state "running (wait: owner=drain, timeout=30m)" as running
    [*] --> wm_unknown
    [*] --> green_ref_absent
    [*] --> release_inactive
    unjudged --> running: begin_proof [CanStartProof] / witness: proof_attempt_started
    unjudged --> faulted: begin_proof [HasUnconfirmedCleanup] / witness: cleanup_unconfirmed_recorded
    unjudged --> red: begin_proof [ShouldReuseCompletedRed] / witness: completed_red_reused
    unjudged --> unjudged: begin_proof [ShouldDeferProofStart] / witness: proof_deferred_lock_or_cadence
    green --> running: begin_proof [CanStartProof] / witness: new_tip_proof_started
    green --> green: begin_proof [ShouldDeferProofStart] / witness: proof_deferred_at_green
    red --> running: begin_proof [CanStartProof] / witness: red_retry_proof_started
    red --> red: begin_proof [ShouldReuseCompletedRed] / witness: completed_red_reused
    unknown --> running: begin_proof [CanStartProof] / witness: unknown_retry_proof_started
    superseded --> running: begin_proof [CanStartProof] / witness: superseded_next_tip_started
    faulted --> running: begin_proof [CanStartProof] / witness: faulted_retry_proof_started
    running --> green: finish_proof [IsProofRunGreen] / witness: proof_verdict_green
    running --> red: finish_proof [IsProofRunRed] / witness: proof_verdict_red
    running --> superseded: finish_proof [IsProofRunSuperseded] / witness: proof_cancelled_superseded
    running --> faulted: finish_proof [IsProofRunFaulted] / witness: proof_fault_recorded
    running --> unknown: finish_proof [IsProofRunUnknown] / witness: proof_verdict_unknown
    unjudged --> running: project_status [IsStatusActiveRunning] / witness: status_running_projected
    unjudged --> green: project_status [IsStatusRunGreen] / witness: status_green_projected
    unjudged --> red: project_status [IsStatusRunRed] / witness: status_red_projected
    unjudged --> unknown: project_status [IsStatusRunUnknown] / witness: status_unknown_projected
    unjudged --> unjudged: project_status [IsStatusUnjudged] / witness: status_unjudged_projected
    wm_unknown --> wm_green: advance_watermark [IsWatermarkPass] / witness: watermark_proved_green
    wm_unknown --> wm_red: advance_watermark [IsWatermarkFail] / witness: watermark_marked_red
    wm_unknown --> wm_unknown: advance_watermark [IsWatermarkUnknownOrCarryNoop] / witness: watermark_unknown_evaluated
    wm_green --> wm_green: advance_watermark [IsWatermarkPass] / witness: watermark_proved_green
    wm_green --> wm_green: advance_watermark [CanCarryForwardWatermark] / witness: watermark_carried_forward_no_overlap
    wm_green --> wm_green: advance_watermark [IsWatermarkCarrySkipped] / witness: watermark_carry_skipped
    wm_green --> wm_red: advance_watermark [IsWatermarkFail] / witness: watermark_marked_red
    wm_green --> wm_unknown: advance_watermark [IsWatermarkUnknown] / witness: watermark_marked_unknown
    wm_red --> wm_green: advance_watermark [IsWatermarkPass] / witness: watermark_repaired_green
    wm_red --> wm_red: advance_watermark [IsWatermarkFail] / witness: watermark_red_retained
    wm_red --> wm_red: advance_watermark [IsWatermarkCarrySkipped] / witness: watermark_red_no_carry
    wm_red --> wm_unknown: advance_watermark [IsWatermarkUnknown] / witness: watermark_marked_unknown
    green_ref_absent --> green_ref_absent: evaluate_green_ref [IsGreenCommitEmpty] / witness: green_ref_absent_evaluated
    green_ref_absent --> green_ref_at_tip: evaluate_green_ref [IsGreenAtTip] / witness: green_ref_at_tip_evaluated
    green_ref_absent --> green_ref_behind: evaluate_green_ref [IsGreenBehindTip] / witness: green_ref_behind_evaluated
    green_ref_absent --> green_ref_rewritten: evaluate_green_ref [IsGreenRewritten] / witness: green_ref_rewritten_evaluated
    green_ref_behind --> green_ref_at_tip: evaluate_green_ref [IsGreenAtTip] / witness: green_ref_at_tip_evaluated
    green_ref_behind --> green_ref_behind: evaluate_green_ref [IsGreenBehindTip] / witness: green_ref_behind_evaluated
    green_ref_behind --> green_ref_rewritten: evaluate_green_ref [IsGreenRewritten] / witness: green_ref_rewritten_evaluated
    green_ref_at_tip --> green_ref_at_tip: evaluate_green_ref [IsGreenAtTip] / witness: green_ref_at_tip_evaluated
    green_ref_at_tip --> green_ref_behind: evaluate_green_ref [IsGreenBehindTip] / witness: green_ref_behind_evaluated
    green_ref_at_tip --> green_ref_rewritten: evaluate_green_ref [IsGreenRewritten] / witness: green_ref_rewritten_evaluated
    green_ref_rewritten --> green_ref_at_tip: evaluate_green_ref [IsGreenAtTip] / witness: green_ref_at_tip_evaluated
    green_ref_rewritten --> green_ref_behind: evaluate_green_ref [IsGreenBehindTip] / witness: green_ref_behind_evaluated
    green_ref_rewritten --> green_ref_rewritten: evaluate_green_ref [IsGreenRewritten] / witness: green_ref_rewritten_evaluated
    green_ref_absent --> green_ref_at_tip: advance_green_ref [CanAdvanceGreenToTip] / witness: green_ref_advanced_to_tip
    green_ref_absent --> green_ref_behind: advance_green_ref [CanAdvanceGreenBehindTip] / witness: green_ref_advanced_monotonically
    green_ref_absent --> green_ref_absent: advance_green_ref [CannotAdvanceGreenRef] / witness: green_ref_advance_blocked
    green_ref_behind --> green_ref_at_tip: advance_green_ref [CanAdvanceGreenToTip] / witness: green_ref_advanced_to_tip
    green_ref_behind --> green_ref_behind: advance_green_ref [CanAdvanceGreenBehindTip] / witness: green_ref_advanced_monotonically
    green_ref_behind --> green_ref_behind: advance_green_ref [CannotAdvanceGreenRef] / witness: green_ref_advance_blocked
    green_ref_at_tip --> green_ref_at_tip: advance_green_ref [CannotAdvanceGreenRef] / witness: green_ref_already_at_tip
    green_ref_rewritten --> green_ref_at_tip: advance_green_ref [CanAdvanceGreenToTip] / witness: green_ref_advanced_to_tip
    green_ref_rewritten --> green_ref_behind: advance_green_ref [CanAdvanceGreenBehindTip] / witness: green_ref_advanced_monotonically
    green_ref_rewritten --> green_ref_rewritten: advance_green_ref [CannotAdvanceGreenRef] / witness: green_ref_advance_blocked
    release_inactive --> release_active: set_release_mode [WantReleaseModeEnabled] / witness: release_mode_enabled
    release_inactive --> release_inactive: set_release_mode [WantReleaseModeDisabled] / witness: release_mode_unchanged_disabled
    release_active --> release_inactive: set_release_mode [WantReleaseModeDisabled] / witness: release_mode_disabled
    release_active --> release_active: set_release_mode [WantReleaseModeEnabled] / witness: release_mode_unchanged_enabled
    release_active --> release_inactive: clear_release_mode_on_green [IsHeavyGreenForReleaseClear] / witness: heavy_gate_green_cleared_release_mode
    release_active --> release_active: clear_release_mode_on_green [IsHeavyNotGreenForReleaseClear] / witness: release_mode_retained_until_green
    release_inactive --> release_inactive: clear_release_mode_on_green / witness: release_mode_inactive
    release_active --> release_active: evaluate_release_gate [IsNonStabilizationItem] / witness: release_mode_holds_ordinary_landing
    release_active --> release_active: evaluate_release_gate [IsStabilizationItemAllowed] / witness: release_mode_admits_stabilization
    release_inactive --> release_inactive: evaluate_release_gate / witness: release_mode_inactive_normal_landing
    unjudged --> retired: retire_lifecycle
    green --> retired: retire_lifecycle
    red --> retired: retire_lifecycle
    unknown --> retired: retire_lifecycle
    superseded --> retired: retire_lifecycle
    faulted --> retired: retire_lifecycle
    wm_unknown --> retired: retire_lifecycle
    wm_green --> retired: retire_lifecycle
    wm_red --> retired: retire_lifecycle
    green_ref_absent --> retired: retire_lifecycle
    green_ref_behind --> retired: retire_lifecycle
    green_ref_at_tip --> retired: retire_lifecycle
    green_ref_rewritten --> retired: retire_lifecycle
    release_inactive --> retired: retire_lifecycle
    release_active --> retired: retire_lifecycle
    running --> faulted: timeout (30m)
    retired --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `unjudged` | initial | — | — | No completed trunk proof verdict exists for the current tip. |
| `running` | wait | drain | `30m` -> `faulted` | A trunk proof attempt holds heavy.lock and heavy-running.lock while judging the current tip. |
| `green` | normal | — | — | The trunk proof run passed at the judged tip. |
| `red` | normal | — | — | The trunk proof run failed on one or more required checks at the judged tip. |
| `unknown` | normal | — | — | The trunk proof outcome is inconclusive (e.g. CAS refused, tip left trunk, or unavailable check). |
| `superseded` | normal | — | — | The in-flight trunk proof was cancelled because the trunk tip advanced while running. |
| `faulted` | normal | — | — | The trunk proof attempt failed due to a runner fault, unconfirmed cleanup, or timeout escalation. |
| `wm_unknown` | initial | — | — | Per-check watermark (the persisted per-check verdict record in check-watermarks.json) has no green or red verdict yet, or was marked unknown. |
| `wm_green` | normal | — | — | Per-check watermark is green at GreenCommit, with its effective read scope (the union of declared and observed path patterns the check reads) recorded. |
| `wm_red` | normal | — | — | Per-check watermark is red since RedSinceCommit, with its observed and effective read scope (the path patterns the check reads) recorded. |
| `green_ref_absent` | initial | — | — | refs/tillr/green does not exist yet. |
| `green_ref_behind` | normal | — | — | refs/tillr/green exists and is a strict ancestor of the trunk tip. |
| `green_ref_at_tip` | normal | — | — | refs/tillr/green matches the trunk tip commit. |
| `green_ref_rewritten` | normal | — | — | refs/tillr/green is not an ancestor of the trunk tip because trunk history was rewritten. |
| `release_inactive` | initial | — | — | Release stabilization mode is disabled; ordinary landings proceed normally and heavy failures follow the configured decouple policy (whether a red heavy gate blocks ordinary landings or only files repair items). |
| `release_active` | normal | — | — | Release stabilization mode is active; non-stabilization landings are held and heavy failures are not decoupled until heavy gate passes. |
| `retired` | terminal | — | — | Proof, watermark, green-ref, or release-mode lifecycle is retired on shutdown; no outgoing transitions are permitted. |

## Transitions

### trunk_proof_lifecycle

Coordinates trunk proof admission, lock/cleanup checks, in-flight execution,
supersession on tip movement, and status projection in heavy-running.json and
heavy.json.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `unjudged` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `CanStartProof` | `proof_attempt_started` | `StartProofAttempt` -> `{Proceed, Result, Detail}` | `running` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `unjudged` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `HasUnconfirmedCleanup` | `cleanup_unconfirmed_recorded` | `RecordCleanupFault` -> `{Proceed, Result, Detail}` | `faulted` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `unjudged` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `ShouldReuseCompletedRed` | `completed_red_reused` | `ReuseCompletedRed` -> `{Proceed, Result, Detail}` | `red` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `unjudged` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `ShouldDeferProofStart` | `proof_deferred_lock_or_cadence` | `DeferProofStart` -> `{Proceed, Result, Detail}` | `unjudged` | `drain` | `(Loop).startHeavy in tools/tillr-drain/drain/heavy_loop.go` |
| `green` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `CanStartProof` | `new_tip_proof_started` | `StartProofAttempt` -> `{Proceed, Result, Detail}` | `running` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `green` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `ShouldDeferProofStart` | `proof_deferred_at_green` | `DeferProofStart` -> `{Proceed, Result, Detail}` | `green` | `drain` | `(Loop).startHeavy in tools/tillr-drain/drain/heavy_loop.go` |
| `red` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `CanStartProof` | `red_retry_proof_started` | `StartProofAttempt` -> `{Proceed, Result, Detail}` | `running` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `red` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `ShouldReuseCompletedRed` | `completed_red_reused` | `ReuseCompletedRed` -> `{Proceed, Result, Detail}` | `red` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `unknown` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `CanStartProof` | `unknown_retry_proof_started` | `StartProofAttempt` -> `{Proceed, Result, Detail}` | `running` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `superseded` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `CanStartProof` | `superseded_next_tip_started` | `StartProofAttempt` -> `{Proceed, Result, Detail}` | `running` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `faulted` | `begin_proof(TipSHA, BaseSHA, LockBusy, ExclusiveActive, RestartPending, CadenceDue, CleanupUnconfirmed, TipEqualsBase, ReusedRed)` | `CanStartProof` | `faulted_retry_proof_started` | `StartProofAttempt` -> `{Proceed, Result, Detail}` | `running` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `running` | `finish_proof(TipSHA, RunResult, Cancelled, Superseded, RunnerFault, Detail)` | `IsProofRunGreen` | `proof_verdict_green` | `CompleteProofGreen` -> `{Result, ShouldClearReleaseMode, ShouldAdvanceGreen}` | `green` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `running` | `finish_proof(TipSHA, RunResult, Cancelled, Superseded, RunnerFault, Detail)` | `IsProofRunRed` | `proof_verdict_red` | `CompleteProofRed` -> `{Result, ShouldClearReleaseMode, ShouldAdvanceGreen}` | `red` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `running` | `finish_proof(TipSHA, RunResult, Cancelled, Superseded, RunnerFault, Detail)` | `IsProofRunSuperseded` | `proof_cancelled_superseded` | `CompleteProofSuperseded` -> `{Result, ShouldClearReleaseMode, ShouldAdvanceGreen}` | `superseded` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `running` | `finish_proof(TipSHA, RunResult, Cancelled, Superseded, RunnerFault, Detail)` | `IsProofRunFaulted` | `proof_fault_recorded` | `CompleteProofFaulted` -> `{Result, ShouldClearReleaseMode, ShouldAdvanceGreen}` | `faulted` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `running` | `finish_proof(TipSHA, RunResult, Cancelled, Superseded, RunnerFault, Detail)` | `IsProofRunUnknown` | `proof_verdict_unknown` | `CompleteProofUnknown` -> `{Result, ShouldClearReleaseMode, ShouldAdvanceGreen}` | `unknown` | `drain` | `(HeavyRunner).RunAttempt in tools/tillr-drain/heavyrun/heavy.go` |
| `unjudged` | `project_status(ActiveRunning, RunResult, RunDetail, RewriteDetail, RunningTip)` | `IsStatusActiveRunning` | `status_running_projected` | `ProjectRunningStatus` -> `{Result, Detail}` | `running` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `unjudged` | `project_status(ActiveRunning, RunResult, RunDetail, RewriteDetail, RunningTip)` | `IsStatusRunGreen` | `status_green_projected` | `ProjectRunStatus` -> `{Result, Detail}` | `green` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `unjudged` | `project_status(ActiveRunning, RunResult, RunDetail, RewriteDetail, RunningTip)` | `IsStatusRunRed` | `status_red_projected` | `ProjectRunStatus` -> `{Result, Detail}` | `red` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `unjudged` | `project_status(ActiveRunning, RunResult, RunDetail, RewriteDetail, RunningTip)` | `IsStatusRunUnknown` | `status_unknown_projected` | `ProjectRunStatus` -> `{Result, Detail}` | `unknown` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `unjudged` | `project_status(ActiveRunning, RunResult, RunDetail, RewriteDetail, RunningTip)` | `IsStatusUnjudged` | `status_unjudged_projected` | `ProjectUnjudgedStatus` -> `{Result, Detail}` | `unjudged` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |

### per_check_watermarks

Pure per-check watermark state transitions for check-watermarks.json,
including pass, fail, unknown, and scope-checked carry-forward (reusing
a prior green watermark at a newer trunk commit when no changed path
since the prior commit overlaps the check's effective read scope).

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `wm_unknown` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkPass` | `watermark_proved_green` | `ApplyWatermarkPass` -> `{Next}` | `wm_green` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_unknown` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkFail` | `watermark_marked_red` | `ApplyWatermarkFail` -> `{Next}` | `wm_red` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_unknown` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkUnknownOrCarryNoop` | `watermark_unknown_evaluated` | `KeepOrMarkWatermarkUnknown` -> `{Next}` | `wm_unknown` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkPass` | `watermark_proved_green` | `ApplyWatermarkPass` -> `{Next}` | `wm_green` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `CanCarryForwardWatermark` | `watermark_carried_forward_no_overlap` | `CarryForwardWatermark` -> `{Next}` | `wm_green` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkCarrySkipped` | `watermark_carry_skipped` | `KeepPriorWatermark` -> `{Next}` | `wm_green` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkFail` | `watermark_marked_red` | `ApplyWatermarkFail` -> `{Next}` | `wm_red` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkUnknown` | `watermark_marked_unknown` | `ApplyWatermarkUnknown` -> `{Next}` | `wm_unknown` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_red` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkPass` | `watermark_repaired_green` | `ApplyWatermarkPass` -> `{Next}` | `wm_green` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_red` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkFail` | `watermark_red_retained` | `ApplyWatermarkFail` -> `{Next}` | `wm_red` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_red` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkCarrySkipped` | `watermark_red_no_carry` | `KeepPriorWatermark` -> `{Next}` | `wm_red` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_red` | `advance_watermark(Prior, Tip, TipTree, ChangedSincePrior, Verdict, NowUnixNano)` | `IsWatermarkUnknown` | `watermark_marked_unknown` | `ApplyWatermarkUnknown` -> `{Next}` | `wm_unknown` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |

### green_ref_lifecycle

Evaluates and monotonically advances refs/tillr/green via compare-and-swap
when all active required heavy checks have proved green commits along
trunk first-parent history.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `green_ref_absent` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenCommitEmpty` | `green_ref_absent_evaluated` | `MarkGreenAbsent` -> `{AtGreen, Detail}` | `green_ref_absent` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_absent` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenAtTip` | `green_ref_at_tip_evaluated` | `MarkGreenAtTip` -> `{AtGreen, Detail}` | `green_ref_at_tip` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_absent` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenBehindTip` | `green_ref_behind_evaluated` | `MarkGreenBehind` -> `{AtGreen, Detail}` | `green_ref_behind` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_absent` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenRewritten` | `green_ref_rewritten_evaluated` | `MarkGreenRewritten` -> `{AtGreen, Detail}` | `green_ref_rewritten` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_behind` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenAtTip` | `green_ref_at_tip_evaluated` | `MarkGreenAtTip` -> `{AtGreen, Detail}` | `green_ref_at_tip` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_behind` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenBehindTip` | `green_ref_behind_evaluated` | `MarkGreenBehind` -> `{AtGreen, Detail}` | `green_ref_behind` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_behind` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenRewritten` | `green_ref_rewritten_evaluated` | `MarkGreenRewritten` -> `{AtGreen, Detail}` | `green_ref_rewritten` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_at_tip` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenAtTip` | `green_ref_at_tip_evaluated` | `MarkGreenAtTip` -> `{AtGreen, Detail}` | `green_ref_at_tip` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_at_tip` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenBehindTip` | `green_ref_behind_evaluated` | `MarkGreenBehind` -> `{AtGreen, Detail}` | `green_ref_behind` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_at_tip` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenRewritten` | `green_ref_rewritten_evaluated` | `MarkGreenRewritten` -> `{AtGreen, Detail}` | `green_ref_rewritten` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_rewritten` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenAtTip` | `green_ref_at_tip_evaluated` | `MarkGreenAtTip` -> `{AtGreen, Detail}` | `green_ref_at_tip` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_rewritten` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenBehindTip` | `green_ref_behind_evaluated` | `MarkGreenBehind` -> `{AtGreen, Detail}` | `green_ref_behind` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_rewritten` | `evaluate_green_ref(GreenCommit, TipCommit, IsAncestor)` | `IsGreenRewritten` | `green_ref_rewritten_evaluated` | `MarkGreenRewritten` -> `{AtGreen, Detail}` | `green_ref_rewritten` | `view` | `ReadStatusForBranch in tools/tillr/heavy/status.go` |
| `green_ref_absent` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CanAdvanceGreenToTip` | `green_ref_advanced_to_tip` | `AdvanceGreenRef` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_at_tip` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_absent` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CanAdvanceGreenBehindTip` | `green_ref_advanced_monotonically` | `AdvanceGreenRef` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_behind` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_absent` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CannotAdvanceGreenRef` | `green_ref_advance_blocked` | `SkipGreenRefAdvance` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_absent` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_behind` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CanAdvanceGreenToTip` | `green_ref_advanced_to_tip` | `AdvanceGreenRef` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_at_tip` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_behind` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CanAdvanceGreenBehindTip` | `green_ref_advanced_monotonically` | `AdvanceGreenRef` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_behind` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_behind` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CannotAdvanceGreenRef` | `green_ref_advance_blocked` | `SkipGreenRefAdvance` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_behind` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_at_tip` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CannotAdvanceGreenRef` | `green_ref_already_at_tip` | `SkipGreenRefAdvance` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_at_tip` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_rewritten` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CanAdvanceGreenToTip` | `green_ref_advanced_to_tip` | `AdvanceGreenRef` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_at_tip` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_rewritten` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CanAdvanceGreenBehindTip` | `green_ref_advanced_monotonically` | `AdvanceGreenRef` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_behind` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_rewritten` | `advance_green_ref(OldGreen, CandidateGreen, TipCommit, IsAncestorOfOld)` | `CannotAdvanceGreenRef` | `green_ref_advance_blocked` | `SkipGreenRefAdvance` -> `{ShouldAdvance, TargetCommit, CASOld}` | `green_ref_rewritten` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |

### release_mode_lifecycle

Governs release stabilization mode activation, landing hold/admission,
decouple policy override, and automatic clearing when the heavy gate
passes on trunk.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `release_inactive` | `set_release_mode(Enabled, Source, Actor, Reason)` | `WantReleaseModeEnabled` | `release_mode_enabled` | `EnableReleaseMode` -> `{Enabled, Changed}` | `release_active` | `operator` | `SetReleaseMode in tools/tillr-drain/internal/heavycadence/release_mode.go` |
| `release_inactive` | `set_release_mode(Enabled, Source, Actor, Reason)` | `WantReleaseModeDisabled` | `release_mode_unchanged_disabled` | `KeepReleaseModeDisabled` -> `{Enabled, Changed}` | `release_inactive` | `operator` | `SetReleaseMode in tools/tillr-drain/internal/heavycadence/release_mode.go` |
| `release_active` | `set_release_mode(Enabled, Source, Actor, Reason)` | `WantReleaseModeDisabled` | `release_mode_disabled` | `DisableReleaseMode` -> `{Enabled, Changed}` | `release_inactive` | `operator` | `SetReleaseMode in tools/tillr-drain/internal/heavycadence/release_mode.go` |
| `release_active` | `set_release_mode(Enabled, Source, Actor, Reason)` | `WantReleaseModeEnabled` | `release_mode_unchanged_enabled` | `KeepReleaseModeEnabled` -> `{Enabled, Changed}` | `release_active` | `operator` | `SetReleaseMode in tools/tillr-drain/internal/heavycadence/release_mode.go` |
| `release_active` | `clear_release_mode_on_green(RunResult, TipSHA)` | `IsHeavyGreenForReleaseClear` | `heavy_gate_green_cleared_release_mode` | `ClearReleaseModeOnGreen` -> `{ShouldClear}` | `release_inactive` | `drain` | `(*Loop).clearReleaseModeOnGreen in tools/tillr-drain/drain/heavycadence_bridge.go` |
| `release_active` | `clear_release_mode_on_green(RunResult, TipSHA)` | `IsHeavyNotGreenForReleaseClear` | `release_mode_retained_until_green` | `RetainReleaseModeOnNonGreen` -> `{ShouldClear}` | `release_active` | `drain` | `(*Loop).clearReleaseModeOnGreen in tools/tillr-drain/drain/heavycadence_bridge.go` |
| `release_inactive` | `clear_release_mode_on_green(RunResult, TipSHA)` | — | `release_mode_inactive` | `ReleaseModeAlreadyInactive` -> `{ShouldClear}` | `release_inactive` | `drain` | `(*Loop).clearReleaseModeOnGreen in tools/tillr-drain/drain/heavycadence_bridge.go` |
| `release_active` | `evaluate_release_gate(IsStabilizationItem, DecoupleTrunkPolicy)` | `IsNonStabilizationItem` | `release_mode_holds_ordinary_landing` | `HoldOrdinaryLandingInReleaseMode` -> `{HoldLanding, DecoupleHeavyFailures}` | `release_active` | `drain` | `(*Loop).holdReleaseMode in tools/tillr-drain/drain/heavycadence_bridge.go` |
| `release_active` | `evaluate_release_gate(IsStabilizationItem, DecoupleTrunkPolicy)` | `IsStabilizationItemAllowed` | `release_mode_admits_stabilization` | `AllowStabilizationLandingInReleaseMode` -> `{HoldLanding, DecoupleHeavyFailures}` | `release_active` | `drain` | `(*Loop).decoupleHeavyFailures in tools/tillr-drain/drain/heavycadence_bridge.go` |
| `release_inactive` | `evaluate_release_gate(IsStabilizationItem, DecoupleTrunkPolicy)` | — | `release_mode_inactive_normal_landing` | `AllowNormalLandingOutsideReleaseMode` -> `{HoldLanding, DecoupleHeavyFailures}` | `release_inactive` | `drain` | `(*Loop).decoupleHeavyFailures in tools/tillr-drain/drain/heavycadence_bridge.go` |

### lifecycle_retirement

Retires non-terminal heavy-proof, watermark, green-ref, and release-mode
states cleanly to the terminal retired state.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `unjudged` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `(*Loop).startHeavy in tools/tillr-drain/drain/heavy_loop.go` |
| `green` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `(*Loop).startHeavy in tools/tillr-drain/drain/heavy_loop.go` |
| `red` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `(*Loop).startHeavy in tools/tillr-drain/drain/heavy_loop.go` |
| `unknown` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `(*Loop).startHeavy in tools/tillr-drain/drain/heavy_loop.go` |
| `superseded` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `(*Loop).startHeavy in tools/tillr-drain/drain/heavy_loop.go` |
| `faulted` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `(*Loop).startHeavy in tools/tillr-drain/drain/heavy_loop.go` |
| `wm_unknown` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_green` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `wm_red` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `AdvanceWatermark in tools/tillr/heavy/watermarks.go` |
| `green_ref_absent` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_behind` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_at_tip` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `green_ref_rewritten` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `DeriveGlobalGreen in tools/tillr-drain/heavyrun/watermarks.go` |
| `release_inactive` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `SetReleaseMode in tools/tillr-drain/internal/heavycadence/release_mode.go` |
| `release_active` | `retire_lifecycle(Reason)` | — | — | `RetireLifecycle` -> `{Retired}` | `retired` | `drain` | `SetReleaseMode in tools/tillr-drain/internal/heavycadence/release_mode.go` |
