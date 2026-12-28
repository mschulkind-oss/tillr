# candidate_landing

Candidate landing (early cut vs final deliverable) and split-parent
completion routing in tillr-drain.
Governs post-gate review stage selection, gate refusal routing, trunk
landing outcome resolution, early vs final item completion, and split-parent
closing check and extension transitions.
Candidate routing covers one landing attempt, not the lifetime of the item
or run. For both recorded and fresh squash conflicts, landCandidate returns
through a repair handler. Pending means repair is outside this router;
even a mechanical rebase under the same run starts a new landing attempt.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> candidate_ready
    note right of candidate_held
        held
    end note
    [*] --> split_waiting_parts
    state "split_checking (wait: owner=seat:review, timeout=30m)" as split_checking
    state "split_extending (wait: owner=seat:design, timeout=30m)" as split_extending
    state "split_defective_extending (wait: owner=seat:design, timeout=30m)" as split_defective_extending
    note right of split_held
        held
    end note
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
    split_waiting_parts --> split_defective_extending: advance_split_parent [SplitHasDefectivePartsAndCanStart]
    split_waiting_parts --> split_checking: advance_split_parent [SplitReadyForClosingCheck]
    split_finding_recorded --> split_defective_extending: advance_split_parent [SplitHasDefectivePartsAndCanStart]
    split_finding_recorded --> split_extending: advance_split_parent [SplitReadyForClosingExtend]
    split_extend_refused --> split_defective_extending: advance_split_parent [SplitHasDefectivePartsAndCanStart]
    split_extend_refused --> split_extending: advance_split_parent [SplitReadyForClosingExtend]
    split_checking --> split_held: settle_split_check [SplitCheckNoTerminalRecord]
    split_checking --> split_held: settle_split_check [SplitCheckRunOrVerdictFailed]
    split_checking --> split_landed: settle_split_check [SplitCheckPassed]
    split_checking --> split_finding_recorded: settle_split_check [SplitCheckNotDone]
    split_checking --> split_held: settle_split_check [SplitCheckDefective]
    split_checking --> split_held: settle_split_check [SplitCheckBlocked]
    split_checking --> split_held: settle_split_check [SplitCheckUnexpectedOutcome]
    split_extending --> split_held: settle_split_extend [SplitExtendNoTerminalRecord]
    split_extending --> split_held: settle_split_extend [SplitExtendOperatorHold]
    split_extending --> split_held: settle_split_extend [SplitExtendRunFailed]
    split_extending --> split_held: settle_split_extend [SplitExtendRepeatRefusal]
    split_extending --> split_held: settle_split_extend [SplitExtendCircuitBreaker]
    split_extending --> split_extend_refused: settle_split_extend [SplitExtendFirstRefusal] / witness: RefusalSeq > prev
    split_extending --> split_closed: settle_split_extend [SplitExtendSuperseded]
    split_extending --> split_waiting_parts: settle_split_extend [SplitExtendApplied] / witness: PartCount > prev
    split_defective_extending --> split_held: settle_split_extend [SplitExtendNoTerminalRecord]
    split_defective_extending --> split_held: settle_split_extend [SplitExtendRunFailed]
    split_defective_extending --> split_held: settle_split_extend [SplitDefectiveOwnerDecision]
    split_defective_extending --> split_held: settle_split_extend [SplitDefectiveRepeatRefusal]
    split_defective_extending --> split_extend_refused: settle_split_extend [SplitDefectiveFirstRefusal] / witness: RefusalSeq > prev
    split_defective_extending --> split_waiting_parts: settle_split_extend [SplitDefectiveExtendApplied] / witness: PartCount > prev
    candidate_early_conflict_pending --> [*]
    candidate_final_conflict_pending --> [*]
    candidate_early_landed --> [*]
    candidate_final_landed --> [*]
    candidate_refused --> [*]
    candidate_held --> [*]
    split_checking --> split_held: timeout (30m)
    split_extending --> split_held: timeout (30m)
    split_defective_extending --> split_held: timeout (30m)
    split_held --> [*]
    split_landed --> [*]
    split_closed --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `candidate_ready` | initial | — | — | Candidate is staged and ready for gate refusal routing or post-gate review stage selection. |
| `candidate_gated` | normal | — | — | Candidate passed gate and post-gate review and is ready for trunk landing or completion. |
| `candidate_early_conflict_pending` | terminal | — | — | handleEarlyCutConflict queues repair behind a running writer or calls applyEarlyCutConflict to raise the conflict for design before another cut. |
| `candidate_final_conflict_pending` | terminal | — | — | conflictFix can verify a mechanically repaired candidate, return the conflict to its producer, restart on a repeat, or record a post-restart conflict for operator intervention. |
| `candidate_early_landed` | terminal | — | — | Early cut landed on trunk; cut worktree is cleaned up and graph state recorded without marking the item landed. |
| `candidate_final_landed` | terminal | — | — | Final candidate landed on trunk and completed through answerBlock, recordLandedJudge, or VerdictPassed and StateLanded. |
| `candidate_refused` | terminal | — | — | Candidate was refused by gate or lander; early cuts also run handleEarlyCutGateRefusal on gate refusal. |
| `candidate_held` | terminal, held | — | — | Candidate landing is held for operator or owner intervention (trunk rewrite or dirty trunk). |
| `split_waiting_parts` | initial | — | — | Split parent is blocked waiting on required child parts; once all required parts land or one closes defective, it advances to closing check or defective repair. |
| `split_checking` | wait | seat:review | `30m` -> `split_held` | Closing check run (RunKindCheck) is verifying the split parent criteria against trunk. |
| `split_finding_recorded` | normal | — | — | Closing check returned not-done and recorded drain.split-closing-finding; ready to dispatch a design extension run. |
| `split_extending` | wait | seat:design | `30m` -> `split_held` | Design extension run (RunKindExtend) is extending the split statement for missing work. |
| `split_defective_extending` | wait | seat:design | `30m` -> `split_held` | Design defective-part repair run (RunKindDefectiveExtend) is replacing defective required parts. |
| `split_extend_refused` | normal | — | — | First invalid extension output recorded drain.split-closing-refused; next pass retries extension before holding on repeat. |
| `split_held` | terminal, held | — | — | Split parent closing is held (drain.split-closing-held recorded for loop, operator, owner, or blocking item). |
| `split_landed` | terminal | — | — | Split parent closing check passed, closing-check.json and drain.graph-completed recorded, and item state set to landed. |
| `split_closed` | terminal | — | — | Split parent closing extension declared all unmet parent criteria superseded by later landed decisions; structured finding, closing-superseded receipt, and drain.split-closing-closed recorded, and item state closed. |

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

### split_parent_completion

Governs split-parent closing verification, not-done finding extension,
defective-part replacement, and terminal hold or landed completion in
splitclosing. Advance observes missing parts, capacity, seats and still-running
runs without dispatching a transition. A successful extension grows the filed
statement (including replaced parts). A refusal settles a distinct active run
with a new event sequence, not a new reason or a bound on future attempts.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `split_waiting_parts` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitHasDefectivePartsAndCanStart` | — | `StartSplitDefectiveExtend` -> `{Action}` | `split_defective_extending` | `seat:design` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_waiting_parts` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitReadyForClosingCheck` | — | `StartSplitClosingCheck` -> `{Action}` | `split_checking` | `seat:review` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_finding_recorded` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitHasDefectivePartsAndCanStart` | — | `StartSplitDefectiveExtend` -> `{Action}` | `split_defective_extending` | `seat:design` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_finding_recorded` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitReadyForClosingExtend` | — | `StartSplitClosingExtend` -> `{Action}` | `split_extending` | `seat:design` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extend_refused` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitHasDefectivePartsAndCanStart` | — | `StartSplitDefectiveExtend` -> `{Action}` | `split_defective_extending` | `seat:design` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extend_refused` | `advance_split_parent(HasDefectiveParts, AllPartsLanded, HasFinding, CanStart, HasDesignSeat, HasReviewSeat)` | `SplitReadyForClosingExtend` | — | `StartSplitClosingExtend` -> `{Action}` | `split_extending` | `seat:design` | `Advance in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckNoTerminalRecord` | — | `HoldSplitCheckLoopRetry` -> `{Action, HeldMover}` | `split_held` | `drain` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckRunOrVerdictFailed` | — | `HoldSplitCheckOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckPassed` | — | `CompleteSplitParentLanded` -> `{Action, HeldMover}` | `split_landed` | `drain` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckNotDone` | — | `RecordSplitClosingFinding` -> `{Action, HeldMover}` | `split_finding_recorded` | `seat:design` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckDefective` | — | `HoldSplitCheckOwner` -> `{Action, HeldMover}` | `split_held` | `owner` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckBlocked` | — | `HoldSplitCheckBlocked` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_checking` | `settle_split_check(NoTerminalRecord, RunFailed, MissingOutput, InvalidVerdict, Outcome)` | `SplitCheckUnexpectedOutcome` | — | `HoldSplitCheckOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleCheck in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitExtendNoTerminalRecord` | — | `HoldSplitExtendLoopRetry` -> `{Action, HeldMover}` | `split_held` | `drain` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitExtendOperatorHold` | — | `HoldSplitExtendOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitExtendRunFailed` | — | `HoldSplitExtendOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitExtendRepeatRefusal` | — | `HoldSplitExtendOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitExtendCircuitBreaker` | — | `HoldSplitExtendOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitExtendFirstRefusal` | `RefusalSeq > prev` | `RefuseSplitExtend` -> `{Action, HeldMover}` | `split_extend_refused` | `seat:design` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitExtendSuperseded` | — | `CloseSplitParentSuperseded` -> `{Action, HeldMover}` | `split_closed` | `drain` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitExtendApplied` | `PartCount > prev` | `ApplySplitExtension` -> `{Action, HeldMover}` | `split_waiting_parts` | `drain` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitExtendNoTerminalRecord` | — | `HoldSplitExtendLoopRetry` -> `{Action, HeldMover}` | `split_held` | `drain` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitExtendRunFailed` | — | `HoldSplitExtendOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitDefectiveOwnerDecision` | — | `HoldSplitExtendOwner` -> `{Action, HeldMover}` | `split_held` | `owner` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitDefectiveRepeatRefusal` | — | `HoldSplitExtendOperator` -> `{Action, HeldMover}` | `split_held` | `operator` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitDefectiveFirstRefusal` | `RefusalSeq > prev` | `RefuseSplitExtend` -> `{Action, HeldMover}` | `split_extend_refused` | `seat:design` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
| `split_defective_extending` | `settle_split_extend(NoTerminalRecord, RunFailed, MissingOutput, InvalidExtension, OwnerDecision, OperatorHold, MissingReplaces, Superseded, RepeatSameRefusal, PreviousRefusalSeq, RefusalSeq, PreviousPartCount, PartCount, ConsecutiveRefusals)` | `SplitDefectiveExtendApplied` | `PartCount > prev` | `ApplySplitExtension` -> `{Action, HeldMover}` | `split_waiting_parts` | `drain` | `settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go` |
