# run_recovery

Derives one ended run's recovery disposition from durable planner and
repeating-call facts. The router owns hold and fresh-attempt selection;
runs, retries, breaker arithmetic, and the decision envelope remain the
authoritative facts.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> run_ended
    state "retry_breaker_held (human_wait: owner=whale)" as retry_breaker_held
    note right of retry_breaker_held
        held
    end note
    state "run_link_missing_held (human_wait: owner=drain)" as run_link_missing_held
    note right of run_link_missing_held
        held
    end note
    state "run_unjudged_held (human_wait: owner=whale)" as run_unjudged_held
    note right of run_unjudged_held
        held
    end note
    state "repeating_call_held (human_wait: owner=drain)" as repeating_call_held
    note right of repeating_call_held
        held
    end note
    run_ended --> retry_breaker_held: evaluate_breaker [BreakerIsTripped]
    run_ended --> generation_cleared: evaluate_breaker [BreakerIsClear]
    run_ended --> run_link_missing_held: evaluate_run [RunLinkIsMissing]
    run_ended --> run_unjudged_held: evaluate_run [RunRequiresUnjudgedAcknowledgement]
    run_ended --> generation_cleared: evaluate_run [InterruptedRunCanRecover]
    run_ended --> fresh_attempt: evaluate_repeating [RecordedFreshAttempt]
    run_ended --> repeating_call_held: evaluate_repeating [RecordedRepeatingHold]
    run_ended --> fresh_attempt: settle_repeating [MayStartFreshAttempt] / RepeatingCallCount < 1
    run_ended --> repeating_call_held: exhausted (RepeatingCallCount >= 1) / escalate_effect HoldExhaustedRepeatingCall
    run_ended --> repeating_call_held: settle_repeating [RepeatingCallMustHold]
    retry_breaker_held --> generation_cleared: recover
    run_link_missing_held --> generation_cleared: recover
    run_unjudged_held --> generation_cleared: recover
    repeating_call_held --> generation_cleared: recover
    fresh_attempt --> [*]
    generation_cleared --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `run_ended` | initial | — | — | One call-local evaluation of an ended run or repeating-call settlement. |
| `retry_breaker_held` | human_wait, held | whale | — | The attempt breaker is tripped and requires operator intervention. |
| `run_link_missing_held` | human_wait, held | drain | — | The run link is missing, unfinished, or lacks a terminal outcome. |
| `run_unjudged_held` | human_wait, held | whale | — | A non-interrupted ended run requires acknowledgement before retry. |
| `repeating_call_held` | human_wait, held | drain | — | The model exhausted the one fresh-session recovery attempt or already recovered in-session. |
| `fresh_attempt` | terminal | — | — | A fresh session may start outside this router call. |
| `generation_cleared` | terminal | — | — | Normal planning or an explicit recovery may resume outside this router call. |

## Transitions

### planner_disposition

Selects the four planner hold sinks and their terminal recovery handoffs.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `run_ended` | `evaluate_breaker(BreakerTripped, BreakerReason)` | `BreakerIsTripped` | — | `HoldBreaker` -> `{Action, Reason}` | `retry_breaker_held` | `drain` | — |
| `run_ended` | `evaluate_breaker(BreakerTripped, BreakerReason)` | `BreakerIsClear` | — | `ClearBreaker` -> `{Action, Reason}` | `generation_cleared` | `drain` | — |
| `run_ended` | `evaluate_run(MissingRun, MissingFinish, NoOutcome, Unjudged, Interrupted, Detail)` | `RunLinkIsMissing` | — | `HoldMissingRun` -> `{Action, Reason}` | `run_link_missing_held` | `drain` | — |
| `run_ended` | `evaluate_run(MissingRun, MissingFinish, NoOutcome, Unjudged, Interrupted, Detail)` | `RunRequiresUnjudgedAcknowledgement` | — | `HoldUnjudgedRun` -> `{Action, Reason}` | `run_unjudged_held` | `drain` | — |
| `run_ended` | `evaluate_run(MissingRun, MissingFinish, NoOutcome, Unjudged, Interrupted, Detail)` | `InterruptedRunCanRecover` | — | `RecoverInterruptedRun` -> `{Action, Reason}` | `generation_cleared` | `drain` | — |
| `run_ended` | `evaluate_repeating(RecordedRoute)` | `RecordedFreshAttempt` | — | `ContinueFreshAttempt` -> `{Action, Reason}` | `fresh_attempt` | `drain` | — |
| `run_ended` | `evaluate_repeating(RecordedRoute)` | `RecordedRepeatingHold` | — | `HoldRecordedRepeatingCall` -> `{Action, Reason}` | `repeating_call_held` | `drain` | — |
| `run_ended` | `settle_repeating(RepeatingCallCount, Recovered, Ended, Backend)` | `MayStartFreshAttempt` | `RepeatingCallCount < 1` (escalate -> `repeating_call_held`) escalate_effect `HoldExhaustedRepeatingCall` | `StartFreshAttempt` -> `{Action, Reason, Route, NextBackend}` | `fresh_attempt` | `drain` | — |
| `run_ended` | `settle_repeating(RepeatingCallCount, Recovered, Ended, Backend)` | `RepeatingCallMustHold` | — | `HoldRepeatingCall` -> `{Action, Reason, Route, NextBackend}` | `repeating_call_held` | `drain` | — |

### held_recovery

Every held state has an explicit release to a new generation.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `retry_breaker_held` | `recover(ItemID)` | — | — | `ClearHeldRecovery` -> `{Action, Reason}` | `generation_cleared` | `operator` | — |
| `run_link_missing_held` | `recover(ItemID)` | — | — | `ClearHeldRecovery` -> `{Action, Reason}` | `generation_cleared` | `operator` | — |
| `run_unjudged_held` | `recover(ItemID)` | — | — | `ClearHeldRecovery` -> `{Action, Reason}` | `generation_cleared` | `operator` | — |
| `repeating_call_held` | `recover(ItemID)` | — | — | `ClearHeldRecovery` -> `{Action, Reason}` | `generation_cleared` | `operator` | — |
