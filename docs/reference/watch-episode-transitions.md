# watch_episode

Watch alert episode lifecycle across firing, holding, acknowledging,
silencing, investigating, resolving, settling, reopening, and remind-after
transitions in tools/tillr/watch. Unifies episode state (open,
acknowledged, silenced, resolved) and settlement_state (uninvestigated,
investigating, investigated, settled) under one statically verified
transition graph and compile-time-checked Step router.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> unopened
    unopened --> silenced: fire [HasActiveSilence]
    unopened --> firing: fire [NoActiveSilence]
    firing --> holding: hold [IsQuietHoldActive]
    holding --> firing: wake [ShouldWakeHeldEpisode] / witness: wake_cause_recorded
    firing --> acknowledged: acknowledge [CanAcknowledgeEpisode]
    holding --> acknowledged: acknowledge [CanAcknowledgeEpisode]
    firing --> silenced: silence
    holding --> silenced: silence
    acknowledged --> silenced: silence
    silenced --> silenced: silence / witness: silence_updated
    resolved --> settled: silence [SilenceKeepsResolved]
    firing --> firing: investigate [CanInvestigateEpisode] / witness: settlement_state_investigated
    holding --> holding: investigate [CanInvestigateEpisode] / witness: settlement_state_investigated
    acknowledged --> acknowledged: investigate [CanInvestigateEpisode] / witness: settlement_state_investigated
    resolved --> resolved: investigate [CanInvestigateEpisode] / witness: settlement_state_investigated
    firing --> firing: settle [CanSettleEpisode] / witness: settlement_state_settled
    holding --> holding: settle [CanSettleEpisode] / witness: settlement_state_settled
    acknowledged --> acknowledged: settle [CanSettleEpisode] / witness: settlement_state_settled
    resolved --> settled: settle [CanAutoOrManualSettleResolved]
    firing --> settled: resolve [IsEpisodeSettled]
    firing --> resolved: resolve [IsEpisodeUnsettled]
    holding --> settled: resolve [IsEpisodeSettled]
    holding --> resolved: resolve [IsEpisodeUnsettled]
    acknowledged --> settled: resolve [IsEpisodeSettled]
    acknowledged --> resolved: resolve [IsEpisodeUnsettled]
    silenced --> settled: resolve
    firing --> firing: reopen [CanReopenFiringEpisode] / witness: reopen_watermark_advanced
    acknowledged --> firing: reopen [HasReopenCause] / witness: reopen_watermark_advanced
    silenced --> firing: reopen [HasReopenCause] / witness: silence_lifted_or_expired
    resolved --> silenced: reopen [ReuseResolvedUnderSilence] / witness: occurrence_count_incremented
    resolved --> firing: reopen [ReuseResolvedToFiring] / witness: occurrence_count_incremented
    firing --> firing: remind [IsReminderDue] / witness: last_reminded_at_updated
    acknowledged --> acknowledged: remind [IsReminderDue] / witness: last_reminded_at_updated
    settled --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `unopened` | initial | - | - | No active alert episode row exists yet for (rule_id, subject_key), or a prior episode reached the terminal settled state and a new episode number is opening. |
| `firing` | normal | - | - | Episode is open and actively firing without an active item-linked quiet hold. Settlement state may be uninvestigated, investigating, investigated, or settled. |
| `holding` | normal | - | - | Episode is open and paused behind an actively progressing governing fix item (QuietActive); no wall-clock ceiling applies while the linked fix item remains active in-queue. |
| `acknowledged` | normal | - | - | Episode has an actor single-instance acknowledgment for the current observed instance, moving settlement_state from uninvestigated to investigating. |
| `silenced` | normal | - | - | Episode is suppressed by an active silence rule with settlement_state=settled and outcome=silence until the silence expires, is lifted, or its fingerprint/item changes. |
| `resolved` | normal | - | - | Condition cleared (state=resolved) while settlement_state is not yet settled; the episode can still be investigated, settled manually or by auto-settle, silenced, or reopened on recurrence. |
| `settled` | terminal | - | - | Episode is both resolved and settled (state=resolved, settlement_state=settled); no outgoing transitions are permitted. Any subsequent recurrence opens a new episode. |

## Transitions

### episode_opening_and_hold

Opens firing or silenced episodes when a rule condition fires, pauses
open episodes behind actively progressing governing fix items, and wakes
held episodes when the linked item stalls, blocks, closes, or recurs.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `unopened` | `fire(AlertID, RuleID, SubjectKey, HasActiveSilence, SilenceID)` | `HasActiveSilence` | - | `OpenSilencedEpisode` -> `{EpisodeState, SettlementState}` | `silenced` | `evaluator` | `(*episodeChanges).open in tools/tillr/watch/eval.go` |
| `unopened` | `fire(AlertID, RuleID, SubjectKey, HasActiveSilence, SilenceID)` | `NoActiveSilence` | - | `OpenFiringEpisode` -> `{EpisodeState, SettlementState}` | `firing` | `evaluator` | `(*episodeChanges).open in tools/tillr/watch/eval.go` |
| `firing` | `hold(AlertID, ItemID, ItemState, QuietActive, QuietReason)` | `IsQuietHoldActive` | - | `HoldBehindFixItem` -> `{QuietActive, QuietReason}` | `holding` | `evaluator` | `evaluateItemQuietState in tools/tillr/watch/quiet.go` |
| `holding` | `wake(AlertID, ItemID, ItemState, ShouldEmitWake, WakeCause)` | `ShouldWakeHeldEpisode` | `wake_cause_recorded` | `WakeHeldEpisode` -> `{EmitWake, WakeCause, ClearQuietWake}` | `firing` | `evaluator` | `evaluateItemQuietState in tools/tillr/watch/quiet.go` |

### acknowledgment_and_silence

Records single-instance operator or agent acknowledgments on open
episodes and applies silence rules across active or resolved episodes.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `firing` | `acknowledge(AlertID, By, HasSettlementCols, SettlementState)` | `CanAcknowledgeEpisode` | - | `AcknowledgeEpisode` -> `{EpisodeState, NextSettlementState}` | `acknowledged` | `operator` | `(Evaluator).Ack in tools/tillr/watch/lifecycle.go` |
| `holding` | `acknowledge(AlertID, By, HasSettlementCols, SettlementState)` | `CanAcknowledgeEpisode` | - | `AcknowledgeEpisode` -> `{EpisodeState, NextSettlementState}` | `acknowledged` | `operator` | `(Evaluator).Ack in tools/tillr/watch/lifecycle.go` |
| `firing` | `silence(AlertID, SilenceID, By, ItemID, KeepResolved, InlineInvestigate)` | - | - | `SilenceActiveEpisode` -> `{EpisodeState, SettlementState, Outcome}` | `silenced` | `operator` | `(Evaluator).Silence in tools/tillr/watch/silences.go` |
| `holding` | `silence(AlertID, SilenceID, By, ItemID, KeepResolved, InlineInvestigate)` | - | - | `SilenceActiveEpisode` -> `{EpisodeState, SettlementState, Outcome}` | `silenced` | `operator` | `(Evaluator).Silence in tools/tillr/watch/silences.go` |
| `acknowledged` | `silence(AlertID, SilenceID, By, ItemID, KeepResolved, InlineInvestigate)` | - | - | `SilenceActiveEpisode` -> `{EpisodeState, SettlementState, Outcome}` | `silenced` | `operator` | `(Evaluator).Silence in tools/tillr/watch/silences.go` |
| `silenced` | `silence(AlertID, SilenceID, By, ItemID, KeepResolved, InlineInvestigate)` | - | `silence_updated` | `SilenceActiveEpisode` -> `{EpisodeState, SettlementState, Outcome}` | `silenced` | `operator` | `(Evaluator).Silence in tools/tillr/watch/silences.go` |
| `resolved` | `silence(AlertID, SilenceID, By, ItemID, KeepResolved, InlineInvestigate)` | `SilenceKeepsResolved` | - | `SilenceResolvedEpisode` -> `{EpisodeState, SettlementState, Outcome}` | `settled` | `operator` | `(Evaluator).Silence in tools/tillr/watch/silences.go` |

### investigation_and_settlement

Records established cause and evidence on unsettled episodes and settles
investigated episodes manually or via auto-settle once a governing fix
item reaches landed or resolved-elsewhere.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `firing` | `investigate(AlertID, By, Cause, Evidence, SettlementState)` | `CanInvestigateEpisode` | `settlement_state_investigated` | `RecordInvestigation` -> `{SettlementState}` | `firing` | `operator` | `(Evaluator).Investigate in tools/tillr/watch/lifecycle.go` |
| `holding` | `investigate(AlertID, By, Cause, Evidence, SettlementState)` | `CanInvestigateEpisode` | `settlement_state_investigated` | `RecordInvestigation` -> `{SettlementState}` | `holding` | `operator` | `(Evaluator).Investigate in tools/tillr/watch/lifecycle.go` |
| `acknowledged` | `investigate(AlertID, By, Cause, Evidence, SettlementState)` | `CanInvestigateEpisode` | `settlement_state_investigated` | `RecordInvestigation` -> `{SettlementState}` | `acknowledged` | `operator` | `(Evaluator).Investigate in tools/tillr/watch/lifecycle.go` |
| `resolved` | `investigate(AlertID, By, Cause, Evidence, SettlementState)` | `CanInvestigateEpisode` | `settlement_state_investigated` | `RecordInvestigation` -> `{SettlementState}` | `resolved` | `operator` | `(Evaluator).Investigate in tools/tillr/watch/lifecycle.go` |
| `firing` | `settle(AlertID, By, Outcome, ItemID, ItemState, SettlementState, InlineInvestigate, AutoSettle)` | `CanSettleEpisode` | `settlement_state_settled` | `SettleEpisode` -> `{SettlementState, Outcome, ClearUnsettled}` | `firing` | `operator` | `(Evaluator).Settle in tools/tillr/watch/lifecycle.go` |
| `holding` | `settle(AlertID, By, Outcome, ItemID, ItemState, SettlementState, InlineInvestigate, AutoSettle)` | `CanSettleEpisode` | `settlement_state_settled` | `SettleEpisode` -> `{SettlementState, Outcome, ClearUnsettled}` | `holding` | `operator` | `(Evaluator).Settle in tools/tillr/watch/lifecycle.go` |
| `acknowledged` | `settle(AlertID, By, Outcome, ItemID, ItemState, SettlementState, InlineInvestigate, AutoSettle)` | `CanSettleEpisode` | `settlement_state_settled` | `SettleEpisode` -> `{SettlementState, Outcome, ClearUnsettled}` | `acknowledged` | `operator` | `(Evaluator).Settle in tools/tillr/watch/lifecycle.go` |
| `resolved` | `settle(AlertID, By, Outcome, ItemID, ItemState, SettlementState, InlineInvestigate, AutoSettle)` | `CanAutoOrManualSettleResolved` | - | `SettleResolvedEpisode` -> `{SettlementState, Outcome, ClearUnsettled}` | `settled` | `evaluator` | `(*episodeChanges).autoSettleInvestigated in tools/tillr/watch/autosettle.go` |

### resolution_and_reopen

Resolves episodes when the rule condition clears, transitions settled
resolved episodes to the terminal settled state, and reopens episodes on
new instances, silence expiry/lift, or recurrence while unsettled.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `firing` | `resolve(AlertID, Reason, SettlementState)` | `IsEpisodeSettled` | - | `ResolveSettledEpisode` -> `{EpisodeState}` | `settled` | `evaluator` | `(*episodeChanges).resolveWithReason in tools/tillr/watch/eval.go` |
| `firing` | `resolve(AlertID, Reason, SettlementState)` | `IsEpisodeUnsettled` | - | `ResolveUnsettledEpisode` -> `{EpisodeState}` | `resolved` | `evaluator` | `(*episodeChanges).resolveWithReason in tools/tillr/watch/eval.go` |
| `holding` | `resolve(AlertID, Reason, SettlementState)` | `IsEpisodeSettled` | - | `ResolveSettledEpisode` -> `{EpisodeState}` | `settled` | `evaluator` | `(*episodeChanges).resolveWithReason in tools/tillr/watch/eval.go` |
| `holding` | `resolve(AlertID, Reason, SettlementState)` | `IsEpisodeUnsettled` | - | `ResolveUnsettledEpisode` -> `{EpisodeState}` | `resolved` | `evaluator` | `(*episodeChanges).resolveWithReason in tools/tillr/watch/eval.go` |
| `acknowledged` | `resolve(AlertID, Reason, SettlementState)` | `IsEpisodeSettled` | - | `ResolveSettledEpisode` -> `{EpisodeState}` | `settled` | `evaluator` | `(*episodeChanges).resolveWithReason in tools/tillr/watch/eval.go` |
| `acknowledged` | `resolve(AlertID, Reason, SettlementState)` | `IsEpisodeUnsettled` | - | `ResolveUnsettledEpisode` -> `{EpisodeState}` | `resolved` | `evaluator` | `(*episodeChanges).resolveWithReason in tools/tillr/watch/eval.go` |
| `silenced` | `resolve(AlertID, Reason, SettlementState)` | - | - | `ResolveSettledEpisode` -> `{EpisodeState}` | `settled` | `evaluator` | `(*episodeChanges).resolveWithReason in tools/tillr/watch/eval.go` |
| `firing` | `reopen(AlertID, Cause, SettlementState, HasActiveSilence, SilenceID)` | `CanReopenFiringEpisode` | `reopen_watermark_advanced` | `ReopenEpisode` -> `{EpisodeState, ClearSilence, ClearAck, ResetSettlement}` | `firing` | `evaluator` | `(*episodeChanges).reopen in tools/tillr/watch/eval.go` |
| `acknowledged` | `reopen(AlertID, Cause, SettlementState, HasActiveSilence, SilenceID)` | `HasReopenCause` | `reopen_watermark_advanced` | `ReopenEpisode` -> `{EpisodeState, ClearSilence, ClearAck, ResetSettlement}` | `firing` | `evaluator` | `(*episodeChanges).reopen in tools/tillr/watch/eval.go` |
| `silenced` | `reopen(AlertID, Cause, SettlementState, HasActiveSilence, SilenceID)` | `HasReopenCause` | `silence_lifted_or_expired` | `ReopenSilencedEpisode` -> `{EpisodeState, ClearSilence, ClearAck, ResetSettlement}` | `firing` | `evaluator` | `LiftSilence in tools/tillr/watch/silences.go` |
| `resolved` | `reopen(AlertID, Cause, SettlementState, HasActiveSilence, SilenceID)` | `ReuseResolvedUnderSilence` | `occurrence_count_incremented` | `ReuseResolvedEpisodeUnderSilence` -> `{EpisodeState, ClearSilence, ClearAck, ResetSettlement}` | `silenced` | `evaluator` | `(*episodeChanges).open in tools/tillr/watch/eval.go` |
| `resolved` | `reopen(AlertID, Cause, SettlementState, HasActiveSilence, SilenceID)` | `ReuseResolvedToFiring` | `occurrence_count_incremented` | `ReuseResolvedEpisode` -> `{EpisodeState, ClearSilence, ClearAck, ResetSettlement}` | `firing` | `evaluator` | `(*episodeChanges).open in tools/tillr/watch/eval.go` |

### remind_after

Evaluates unsettled_remind_after eligibility for open or acknowledged
episodes that are not settled, not quiet-held behind an active fix item,
and not escalated to owner or claimed by triage.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `firing` | `remind(AlertID, SettlementState, EscalatedTo, EscalationRung, ActiveTriageRunID, QuietActive, ElapsedMS, RemindAfterMS, RemindedRecently)` | `IsReminderDue` | `last_reminded_at_updated` | `MarkEpisodeReminded` -> `{Due}` | `firing` | `evaluator` | `(Evaluator).UnsettledReminders in tools/tillr/watch/delivery.go` |
| `acknowledged` | `remind(AlertID, SettlementState, EscalatedTo, EscalationRung, ActiveTriageRunID, QuietActive, ElapsedMS, RemindAfterMS, RemindedRecently)` | `IsReminderDue` | `last_reminded_at_updated` | `MarkEpisodeReminded` -> `{Due}` | `acknowledged` | `evaluator` | `(Evaluator).UnsettledReminders in tools/tillr/watch/delivery.go` |
