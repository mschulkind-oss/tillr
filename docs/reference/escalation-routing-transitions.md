# escalation_routing

Declarative escalation hold routing and terminal authority endpoints.
Escalation policy sm_state values and timeout targets bind to this graph.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> held
    state "held (wait: owner=drain, timeout=30m)" as held
    state "whale_held (wait: owner=drain, timeout=30m)" as whale_held
    state "owner_wait (human_wait: owner=owner)" as owner_wait
    held --> whale_held: timeout
    whale_held --> routed: timeout
    whale_held --> routed: clear
    held --> owner_wait: route_owner_question
    owner_wait --> routed: answer
    held --> routed: clear
    held --> whale_held: timeout (30m)
    whale_held --> routed: timeout (30m)
    routed --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `held` | initial, wait | drain | `30m` -> `whale_held` | Active machinery or seat work is held behind a bound executable mover. |
| `whale_held` | wait | drain | `30m` -> `routed` | A timed hold has exhausted its local bound and is routed to the live whale machinery handler. |
| `owner_wait` | human_wait | owner | — | A genuine owner question waits as question-open rather than as a machinery conflict hold. |
| `routed` | terminal | — | — | The hold was cleared, answered, or moved to an executable terminal route. |

## Transitions

### bounded_machinery_routing

Every timed hold has an explicit bound; an expired machinery hold remains whale-routed.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `held` | `timeout` | — | — | — | `whale_held` | `drain` | `drain:whaleBoundPromote` |
| `whale_held` | `timeout` | — | — | — | `routed` | `drain` | `drain:whaleBoundPromote` |
| `whale_held` | `clear` | — | — | — | `routed` | `hold_mover` | — |
| `held` | `route_owner_question` | — | — | — | `owner_wait` | `drain` | `rung:owner:question` |
| `owner_wait` | `answer` | — | — | — | `routed` | `owner` | — |
| `held` | `clear` | — | — | — | `routed` | `hold_mover` | — |
