# landing

Persistent landing claim lifecycle in landing_claims, coordinating the
two-phase SQLite claim around Git trunk publication.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> prepared
    [*] --> publishing
    prepared --> publishing: publish
    prepared --> abandoned: abandon
    publishing --> recorded: record
    publishing --> abandoned: abandon
    recorded --> [*]
    abandoned --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `prepared` | initial | — | — | — |
| `publishing` | initial | — | — | — |
| `recorded` | terminal | — | — | — |
| `abandoned` | terminal | — | — | — |

## Transitions

### landing_store_lifecycle

A claim enters publishing before Git moves and settles to recorded or
abandoned, after which the reclaimable row may be deleted.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `prepared` | `publish(RunID)` | — | — | — | `publishing` | `land` | `claimPrepareAndPublishTx in tools/tillr-land/land/landing_machine.go` |
| `prepared` | `abandon(RunID)` | — | — | — | `abandoned` | `land` | `settleClaimAbandonedTx in tools/tillr-land/land/landing_machine.go` |
| `publishing` | `record(RunID)` | — | — | — | `recorded` | `land` | `settleClaimRecordedTx in tools/tillr-land/land/landing_machine.go` |
| `publishing` | `abandon(RunID)` | — | — | — | `abandoned` | `land` | `settleClaimAbandonedTx in tools/tillr-land/land/landing_machine.go` |
