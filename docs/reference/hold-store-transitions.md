# hold

Persistent store lifecycle for item holds in the holds table.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> active
    active --> cleared: clear
    active --> superseded: supersede
    cleared --> [*]
    superseded --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `active` | initial | — | — | — |
| `cleared` | terminal | — | — | — |
| `superseded` | terminal | — | — | — |

## Transitions

### hold_store_lifecycle

A hold starts active and transitions atomically via compare-and-swap on
generation to cleared (by its authorized mover) or superseded (by a newer
hold on the same item_id and cause).

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `active` | `clear(HoldID, Mover, InputDigest)` | — | — | — | `cleared` | `hold_mover` | `ClearHold in tools/tillr-item/item/hold.go` |
| `active` | `supersede(HoldID, NewHoldID)` | — | — | — | `superseded` | `hold_writer` | `RecordHold in tools/tillr-item/item/hold.go` |
