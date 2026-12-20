# landing

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> in_flight
    state "in-flight (wait: owner=worker, timeout=1m)" as in_flight
    note right of in_flight
        locks=lane,trunk
    end note
    note right of blocked
        held
    end note
    in_flight --> blocked: resolve on_error fatal
    in_flight --> in_flight: resolve on_error transient / Attempts < 3
    in_flight --> blocked: exhausted (Attempts >= 3) / escalate_effect Cleanup
    in_flight --> blocked: timeout (1m)
    blocked --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `in-flight` | initial, wait, locks=lane,trunk | worker | `1m` -> `blocked` | - |
| `blocked` | terminal, held | - | - | - |

## Error Classes

| Error | Retry policy | Escalate | Code | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `fatal` | non_retryable | `blocked` | `ReasonFatal` | Cannot retry \| stop. |
| `transient` | retryable | - | - | - |

## Transitions

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `in-flight` | `resolve(Reason, Attempts)` on_error `fatal` | - | - | - | `blocked` | - | - |
| `in-flight` | `resolve(Reason, Attempts)` on_error `transient` | - | `Attempts < 3` (escalate -> `blocked`) escalate_effect `Cleanup` | - | `in-flight` | - | - |
