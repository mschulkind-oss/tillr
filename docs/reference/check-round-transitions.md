# check_round

The drain alone records each orchestrator check round and its terminal routing.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> round_closed
    note right of round_held
        held
    end note
    round_closed --> round_checking: begin_round [IsCheckRound]
    round_checking --> round_passed: settle_round [IsCheckPass]
    round_checking --> round_returned: settle_round [IsCheckFindings]
    round_checking --> round_held: settle_round [IsCheckHold]
    round_passed --> [*]
    round_returned --> [*]
    round_held --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `round_closed` | initial | - | - | The wrapped workflow stage has closed and a check round has not started. |
| `round_checking` | normal | - | - | Checker hooks are running outside agent sessions. |
| `round_passed` | terminal | - | - | The verifier satisfied the checked stage. |
| `round_returned` | terminal | - | - | Novel findings are routed back to repair actors. |
| `round_held` | terminal, held | - | - | Checker infrastructure, configuration, unreadable output, repeats, or hard failure require a hold or escalation. |

## Transitions

### drain_check_round

Only the drain transition writer persists check round changes and loop.check events.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `round_closed` | `begin_round(Round)` | `IsCheckRound` | - | `BeginCheckRound` -> `{Round}` | `round_checking` | `drain` | `TransitionWriter in tools/tillr-drain/internal/checkloop/writer.go` |
| `round_checking` | `settle_round(Outcome)` | `IsCheckPass` | - | `SettleCheckRound` -> `{Outcome}` | `round_passed` | `drain` | `TransitionWriter in tools/tillr-drain/internal/checkloop/writer.go` |
| `round_checking` | `settle_round(Outcome)` | `IsCheckFindings` | - | `SettleCheckRound` -> `{Outcome}` | `round_returned` | `drain` | `TransitionWriter in tools/tillr-drain/internal/checkloop/writer.go` |
| `round_checking` | `settle_round(Outcome)` | `IsCheckHold` | - | `SettleCheckRound` -> `{Outcome}` | `round_held` | `drain` | `TransitionWriter in tools/tillr-drain/internal/checkloop/writer.go` |
