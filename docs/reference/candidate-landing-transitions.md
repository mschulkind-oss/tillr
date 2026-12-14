# candidate_landing

Candidate landing (early cut vs final deliverable) and split-parent
completion routing in tillr-drain.
Governs post-gate review stage selection, gate refusal routing, trunk
landing outcome resolution, early vs final item completion, and split-parent
closing check and extension transitions.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> candidate_ready
    state "candidate_early_conflict_pending (wait: owner=drain, timeout=5m)" as candidate_early_conflict_pending
    state "candidate_final_conflict_pending (wait: owner=seat:build, timeout=30m)" as candidate_final_conflict_pending
    note right of candidate_held
        held
    end note
    [*] --> split_waiting_parts
    state "split_checking (wait: owner=seat:review, timeout=30m)" as split_checking
    state "split_extending (wait: owner=seat:design, timeout=30m)" as split_extending
    state "split_defective_extending (wait: owner=seat:design, timeout=30m)" as split_defective_extending
    candidate_ready --> candidate_gated: route_post_gate [IsEarlyCutOrDesignStage]
    candidate_ready --> candidate_gated: route_post_gate [IsFinalMergeStage]
    candidate_ready --> candidate_refused: gate_refused [IsEarlyCandidate]
    candidate_ready --> candidate_refused: gate_refused [IsFinalCandidate]
    candidate_gated --> candidate_early_conflict_pending: resolve_land_outcome [IsEarlyCutConflict]
    candidate_gated --> candidate_final_conflict_pending: resolve_land_outcome [IsFinalSquashConflict]
    candidate_gated --> candidate_held: resolve_land_outcome on_error trunk_rewritten
    candidate_gated --> candidate_held: resolve_land_outcome on_error trunk_worktree_uncommitted
    candidate_gated --> candidate_final_landed: resolve_land_outcome [IsLandAlreadyOnTrunk]
    candidate_gated --> candidate_early_landed: resolve_land_outcome [IsEarlyCutLanded]
    candidate_gated --> candidate_final_landed: resolve_land_outcome [IsFinalCandidateLanded]
    candidate_gated --> candidate_refused: resolve_land_outcome [IsLandRefused]
    candidate_gated --> candidate_early_landed: complete_landed_candidate [IsEarlyLandedCompletion]
    candidate_gated --> candidate_final_landed: complete_landed_candidate [IsFinalLandedCompletion]
    candidate_early_conflict_pending --> candidate_ready: settle_conflict_pending [ConflictRequeued] / witness: conflict_recut_dispatched
    candidate_early_conflict_pending --> candidate_held: settle_conflict_pending [ConflictEscalatedToHold]
    candidate_final_conflict_pending --> candidate_ready: settle_conflict_pending [ConflictRequeued] / witness: conflict_fix_dispatched
    candidate_final_conflict_pending --> candidate_held: settle_conflict_pending [ConflictEscalatedToHold]
    split_waiting_parts --> split_defective_extending: advance_split_parent [SplitHasDefectivePartsAndCanStart]
    split_waiting_parts --> split_checking: advance_split_parent [SplitReadyForClosingCheck]
    split_waiting_parts --> split_waiting_parts: advance_split_parent [SplitWaitingOnPartsOrCapacity] / witness: parts_or_capacity_pending
    split_finding_recorded --> split_defective_extending: advance_split_parent [SplitHasDefectivePartsAndCanStart]
    split_finding_recorded --> split_extending: advance_split_parent [SplitReadyForClosingExtend]
    split_finding_recorded --> split_finding_recorded: advance_split_parent [SplitExtendWaitingCapacity] / witness: extend_capacity_pending
    split_extend_refused --> split_defective_extending: advance_split_parent [SplitHasDefectivePartsAndCanStart]
    split_extend_refused --> split_extending: advance_split_parent [SplitReadyForClosingExtend]
    split_extend_refused --> split_extend_refused: advance_split_parent [SplitExtendWaitingCapacity] / witness: extend_retry_capacity_pending
    split_checking --> split_checking: settle_split_check [SplitCheckStillRunning] / witness: closing_check_running
    split_checking --> split_held: settle_split_check [SplitCheckNoTerminalRecord]
    split_checking --> split_held: settle_split_check [SplitCheckRunOrVerdictFailed]
    split_checking --> split_landed: settle_split_check [SplitCheckPassed]
    split_checking --> split_finding_recorded: settle_split_check [SplitCheckNotDone]
    split_checking --> split_held: settle_split_check [SplitCheckDefective]
    split_checking --> split_held: settle_split_check [SplitCheckBlocked]
    split_checking --> split_held: settle_split_check [SplitCheckUnexpectedOutcome]
    split_extending --> split_extending: settle_split_extend [SplitExtendStillRunning] / witness: closing_extend_running
    split_extending --> split_held: settle_split_extend [SplitExtendNoTerminalRecord]
    split_extending --> split_held: settle_split_extend [SplitExtendRunFailed]
    split_extending --> split_held: settle_split_extend [SplitExtendRepeatRefusal]
    split_extending --> split_extend_refused: settle_split_extend [SplitExtendFirstRefusal] / witness: refusal_reason_recorded
    split_extending --> split_waiting_parts: settle_split_extend [SplitExtendApplied] / witness: split_extended
    split_defective_extending --> split_defective_extending: settle_split_extend [SplitExtendStillRunning] / witness: defective_extend_running
    split_defective_extending --> split_held: settle_split_extend [SplitExtendNoTerminalRecord]
    split_defective_extending --> split_held: settle_split_extend [SplitExtendRunFailed]
    split_defective_extending --> split_held: settle_split_extend [SplitDefectiveOwnerDecision]
    split_defective_extending --> split_held: settle_split_extend [SplitDefectiveRepeatRefusal]
    split_defective_extending --> split_extend_refused: settle_split_extend [SplitDefectiveFirstRefusal] / witness: refusal_reason_recorded
    split_defective_extending --> split_waiting_parts: settle_split_extend [SplitDefectiveExtendApplied] / witness: split_defective_replaced
    candidate_early_conflict_pending --> candidate_held: timeout (5m)
    candidate_final_conflict_pending --> candidate_held: timeout (30m)
    candidate_early_landed --> [*]
    candidate_final_landed --> [*]
    candidate_refused --> [*]
    candidate_held --> [*]
    split_checking --> split_held: timeout (30m)
    split_extending --> split_held: timeout (30m)
    split_defective_extending --> split_held: timeout (30m)
    split_held --> [*]
    split_landed --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `candidate_ready` | initial | — | — | Candidate is staged and ready for gate refusal routing or post-gate review stage selection. |
| `candidate_gated` | normal | — | — | Candidate passed gate and post-gate review and is ready for trunk landing or completion. |
| `candidate_early_conflict_pending` | wait | drain | `5m` -> `candidate_held` | Early cut hit a squash conflict and is routed to handleEarlyCutConflict for re-cut or conflict escalation. |
| `candidate_final_conflict_pending` | wait | seat:build | `30m` -> `candidate_held` | Final candidate hit a squash conflict and is routed to conflictFix for a bounded build conflict repair. |
| `candidate_early_landed` | terminal | — | — | Early cut landed on trunk; cut worktree is cleaned up and graph state recorded without marking the item landed. |
| `candidate_final_landed` | terminal | — | — | Final candidate landed on trunk and completed through answerBlock, recordLandedJudge, or VerdictPassed and StateLanded. |
| `candidate_refused` | terminal | — | — | Candidate was refused by gate or lander; early cuts also run handleEarlyCutGateRefusal on gate refusal. |
| `candidate_held` | terminal, held | — | — | Candidate landing is held for operator or owner intervention (trunk rewrite, dirty trunk, or escalated conflict). |
| `split_waiting_parts` | initial | — | — | Split parent is blocked waiting on required child parts; once all required parts land or one closes defective, it advances to closing check or defective repair. |
| `split_checking` | wait | seat:review | `30m` -> `split_held` | Closing check run (RunKindCheck) is verifying the split parent criteria against trunk. |
| `split_finding_recorded` | normal | — | — | Closing check returned not-done and recorded drain.split-closing-finding; ready to dispatch a design extension run. |
| `split_extending` | wait | seat:design | `30m` -> `split_held` | Design extension run (RunKindExtend) is extending the split statement for missing work. |
| `split_defective_extending` | wait | seat:design | `30m` -> `split_held` | Design defective-part repair run (RunKindDefectiveExtend) is replacing defective required parts. |
| `split_extend_refused` | normal | — | — | First invalid extension output recorded drain.split-closing-refused; next pass retries extension before holding on repeat. |
| `split_held` | terminal | — | — | Split parent closing is held (drain.split-closing-held recorded for loop, operator, owner, or blocking item). |
| `split_landed` | terminal | — | — | Split parent closing check passed, closing-check.json and drain.graph-completed recorded, and item state set to landed. |

## Error Classes

| Error | Retry policy | Escalate | Code | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `trunk_rewritten` | non_retryable | `candidate_held` | `ReasonTrunkRewritten in tools/tillr-land/land/landing.go` | — |
| `trunk_worktree_uncommitted` | non_retryable | `candidate_held` | `ReasonTrunkUncommitted in tools/tillr-land/land/landing.go` | — |

## Transitions

### candidate_landing_routing

Routes early cut vs final deliverable candidates through post-gate stage
selection, gate refusal handling, trunk landing outcome resolution, and
final item completion.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `candidate_ready` | `route_post_gate(LandingKind, IsDesignItem)` | `IsEarlyCutOrDesignStage` | — | `SelectEarlyCutStage` -> `{Stage}` | `candidate_gated` | `drain` | `postGateStage in tools/tillr-drain/drain/judge_landing.go` |
| `candidate_ready` | `route_post_gate(LandingKind, IsDesignItem)` | `IsFinalMergeStage` | — | `SelectFinalMergeStage` -> `{Stage}` | `candidate_gated` | `drain` | `postGateStage in tools/tillr-drain/drain/judge_landing.go` |
| `candidate_ready` | `gate_refused(LandingKind)` | `IsEarlyCandidate` | — | `RouteEarlyGateRefusal` -> `{HandleEarlyCutGateRefusal}` | `candidate_refused` | `drain` | `(*Loop).verifyStepOnce in tools/tillr-drain/drain/loop.go` |
| `candidate_ready` | `gate_refused(LandingKind)` | `IsFinalCandidate` | — | `RouteFinalGateRefusal` -> `{HandleEarlyCutGateRefusal}` | `candidate_refused` | `drain` | `(*Loop).verifyStepOnce in tools/tillr-drain/drain/loop.go` |
| `candidate_gated` | `resolve_land_outcome(LandingKind, HasBlockConflict, HasRequest, LandResult, LandReason, QuestionRef, ConflictStatus, HasJudge)` | `IsEarlyCutConflict` | — | `RouteEarlyCutConflict` -> `{Action, AnswerBlock, RecordJudge, MarkItemLanded, CleanupEarlyCut}` | `candidate_early_conflict_pending` | `drain` | `(*Loop).landCandidate in tools/tillr-drain/drain/loop.go` |
| `candidate_gated` | `resolve_land_outcome(LandingKind, HasBlockConflict, HasRequest, LandResult, LandReason, QuestionRef, ConflictStatus, HasJudge)` | `IsFinalSquashConflict` | — | `RouteFinalConflictFix` -> `{Action, AnswerBlock, RecordJudge, MarkItemLanded, CleanupEarlyCut}` | `candidate_final_conflict_pending` | `seat:build` | `(*Loop).landCandidate in tools/tillr-drain/drain/loop.go` |
| `candidate_gated` | `resolve_land_outcome(LandingKind, HasBlockConflict, HasRequest, LandResult, LandReason, QuestionRef, ConflictStatus, HasJudge)` on_error `trunk_rewritten` | — | — | `HoldLandingRefusal` -> `{Action, AnswerBlock, RecordJudge, MarkItemLanded, CleanupEarlyCut}` | `candidate_held` | `operator` | `(*Loop).landCandidate in tools/tillr-drain/drain/loop.go` |
| `candidate_gated` | `resolve_land_outcome(LandingKind, HasBlockConflict, HasRequest, LandResult, LandReason, QuestionRef, ConflictStatus, HasJudge)` on_error `trunk_worktree_uncommitted` | — | — | `HoldLandingRefusal` -> `{Action, AnswerBlock, RecordJudge, MarkItemLanded, CleanupEarlyCut}` | `candidate_held` | `operator` | `(*Loop).landCandidate in tools/tillr-drain/drain/loop.go` |
| `candidate_gated` | `resolve_land_outcome(LandingKind, HasBlockConflict, HasRequest, LandResult, LandReason, QuestionRef, ConflictStatus, HasJudge)` | `IsLandAlreadyOnTrunk` | — | `SettleAlreadyOnTrunk` -> `{Action, AnswerBlock, RecordJudge, MarkItemLanded, CleanupEarlyCut}` | `candidate_final_landed` | `drain` | `(*Loop).landCandidate in tools/tillr-drain/drain/loop.go` |
| `candidate_gated` | `resolve_land_outcome(LandingKind, HasBlockConflict, HasRequest, LandResult, LandReason, QuestionRef, ConflictStatus, HasJudge)` | `IsEarlyCutLanded` | — | `CompleteEarlyCutOutcome` -> `{Action, AnswerBlock, RecordJudge, MarkItemLanded, CleanupEarlyCut}` | `candidate_early_landed` | `drain` | `(*Loop).landCandidate in tools/tillr-drain/drain/loop.go` |
| `candidate_gated` | `resolve_land_outcome(LandingKind, HasBlockConflict, HasRequest, LandResult, LandReason, QuestionRef, ConflictStatus, HasJudge)` | `IsFinalCandidateLanded` | — | `CompleteFinalOutcome` -> `{Action, AnswerBlock, RecordJudge, MarkItemLanded, CleanupEarlyCut}` | `candidate_final_landed` | `drain` | `(*Loop).landCandidate in tools/tillr-drain/drain/loop.go` |
| `candidate_gated` | `resolve_land_outcome(LandingKind, HasBlockConflict, HasRequest, LandResult, LandReason, QuestionRef, ConflictStatus, HasJudge)` | `IsLandRefused` | — | `RefuseLanding` -> `{Action, AnswerBlock, RecordJudge, MarkItemLanded, CleanupEarlyCut}` | `candidate_refused` | `drain` | `(*Loop).landCandidate in tools/tillr-drain/drain/loop.go` |
| `candidate_gated` | `complete_landed_candidate(LandingKind, HasBlockConflict, QuestionRef, ConflictStatus, HasJudge)` | `IsEarlyLandedCompletion` | — | `CompleteEarlyCutLanding` -> `{EarlyCut, AnswerBlock, RecordJudge, MarkItemLanded}` | `candidate_early_landed` | `drain` | `(*Loop).completeItem in tools/tillr-drain/drain/workflow_exit.go` |
| `candidate_gated` | `complete_landed_candidate(LandingKind, HasBlockConflict, QuestionRef, ConflictStatus, HasJudge)` | `IsFinalLandedCompletion` | — | `CompleteFinalLanding` -> `{EarlyCut, AnswerBlock, RecordJudge, MarkItemLanded}` | `candidate_final_landed` | `drain` | `(*Loop).completeItem in tools/tillr-drain/drain/workflow_exit.go` |
| `candidate_early_conflict_pending` | `settle_conflict_pending(Requeued)` | `ConflictRequeued` | `conflict_recut_dispatched` | — | `candidate_ready` | `drain` | `(*Loop).handleEarlyCutConflict in tools/tillr-drain/drain/owner_question.go` |
| `candidate_early_conflict_pending` | `settle_conflict_pending(Requeued)` | `ConflictEscalatedToHold` | — | `EscalateConflictHold` -> `{Escalated}` | `candidate_held` | `operator` | `(*Loop).handleEarlyCutConflict in tools/tillr-drain/drain/owner_question.go` |
| `candidate_final_conflict_pending` | `settle_conflict_pending(Requeued)` | `ConflictRequeued` | `conflict_fix_dispatched` | — | `candidate_ready` | `seat:build` | `(*Loop).conflictFix in tools/tillr-drain/drain/conflict.go` |
| `candidate_final_conflict_pending` | `settle_conflict_pending(Requeued)` | `ConflictEscalatedToHold` | — | `EscalateConflictHold` -> `{Escalated}` | `candidate_held` | `operator` | `(*Loop).conflictFix in tools/tillr-drain/drain/conflict.go` |

### split_parent_completion

Governs split-parent closing verification, not-done finding extension,
defective-part replacement, and terminal hold or landed completion in
splitclosing.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `split_waiting_parts` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitHasDefectivePartsAndCanStart` | — | `StartSplitDefectiveExtend` -> `{Action}` | `split_defective_extending` | `seat:design` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_waiting_parts` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitReadyForClosingCheck` | — | `StartSplitClosingCheck` -> `{Action}` | `split_checking` | `seat:review` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_waiting_parts` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitWaitingOnPartsOrCapacity` | `parts_or_capacity_pending` | `DeferSplitAdvance` -> `{Action}` | `split_waiting_parts` | `drain` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_finding_recorded` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitHasDefectivePartsAndCanStart` | — | `StartSplitDefectiveExtend` -> `{Action}` | `split_defective_extending` | `seat:design` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_finding_recorded` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitReadyForClosingExtend` | — | `StartSplitClosingExtend` -> `{Action}` | `split_extending` | `seat:design` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_finding_recorded` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitExtendWaitingCapacity` | `extend_capacity_pending` | `DeferSplitAdvance` -> `{Action}` | `split_finding_recorded` | `drain` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extend_refused` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitHasDefectivePartsAndCanStart` | — | `StartSplitDefectiveExtend` -> `{Action}` | `split_defective_extending` | `seat:design` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extend_refused` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitReadyForClosingExtend` | — | `StartSplitClosingExtend` -> `{Action}` | `split_extending` | `seat:design` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extend_refused` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitExtendWaitingCapacity` | `extend_retry_capacity_pending` | `DeferSplitAdvance` -> `{Action}` | `split_extend_refused` | `drain` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckStillRunning` | `closing_check_running` | `KeepSplitCheckRunning` -> `{Action, HeldMover}` | `split_checking` | `seat:review` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckNoTerminalRecord` | — | `HoldSplitCheckLoopRetry` -> `{Action, HeldMover}` | `split_held` | `drain` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckRunOrVerdictFailed` | — | `HoldSplitCheckOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckPassed` | — | `CompleteSplitParentLanded` -> `{Action, HeldMover}` | `split_landed` | `drain` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckNotDone` | — | `RecordSplitClosingFinding` -> `{Action, HeldMover}` | `split_finding_recorded` | `seat:design` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckDefective` | — | `HoldSplitCheckOwner` -> `{Action, HeldMover}` | `split_held` | `owner` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckBlocked` | — | `HoldSplitCheckBlocked` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckUnexpectedOutcome` | — | `HoldSplitCheckOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitExtendStillRunning` | `closing_extend_running` | `KeepSplitExtendRunning` -> `{Action, HeldMover}` | `split_extending` | `seat:design` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitExtendNoTerminalRecord` | — | `HoldSplitExtendLoopRetry` -> `{Action, HeldMover}` | `split_held` | `drain` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitExtendRunFailed` | — | `HoldSplitExtendOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitExtendRepeatRefusal` | — | `HoldSplitExtendOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitExtendFirstRefusal` | `refusal_reason_recorded` | `RefuseSplitExtend` -> `{Action, HeldMover}` | `split_extend_refused` | `seat:design` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitExtendApplied` | `split_extended` | `ApplySplitExtension` -> `{Action, HeldMover}` | `split_waiting_parts` | `drain` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitExtendStillRunning` | `defective_extend_running` | `KeepSplitExtendRunning` -> `{Action, HeldMover}` | `split_defective_extending` | `seat:design` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitExtendNoTerminalRecord` | — | `HoldSplitExtendLoopRetry` -> `{Action, HeldMover}` | `split_held` | `drain` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitExtendRunFailed` | — | `HoldSplitExtendOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitDefectiveOwnerDecision` | — | `HoldSplitExtendOwner` -> `{Action, HeldMover}` | `split_held` | `owner` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitDefectiveRepeatRefusal` | — | `HoldSplitExtendOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitDefectiveFirstRefusal` | `refusal_reason_recorded` | `RefuseSplitExtend` -> `{Action, HeldMover}` | `split_extend_refused` | `seat:design` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(RunRunning, NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, MissingReplaces, RepeatSameRefusal)` | `SplitDefectiveExtendApplied` | `split_defective_replaced` | `ApplySplitExtension` -> `{Action, HeldMover}` | `split_waiting_parts` | `drain` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
