# run

Persistent run execution lifecycle on the runs table, including retry and
resume edges out of interrupted and failed states.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> staged
    [*] --> running
    staged --> running: start / witness: generation + 1
    staged --> succeeded: succeed
    staged --> failed: fail / witness: generation + 1
    staged --> interrupted: interrupt / witness: generation + 1
    staged --> cancelled: cancel
    running --> stopping: stop
    running --> succeeded: succeed
    running --> failed: fail / witness: generation + 1
    running --> interrupted: interrupt / witness: generation + 1
    running --> cancelled: cancel
    stopping --> succeeded: succeed
    stopping --> failed: fail / witness: generation + 1
    stopping --> interrupted: interrupt / witness: generation + 1
    stopping --> cancelled: cancel
    interrupted --> running: resume / witness: generation + 1
    failed --> running: resume / witness: generation + 1
    succeeded --> [*]
    failed --> [*]
    interrupted --> [*]
    cancelled --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `staged` | initial | — | — | — |
| `running` | initial | — | — | — |
| `stopping` | normal | — | — | — |
| `succeeded` | terminal | — | — | — |
| `failed` | terminal | — | — | — |
| `interrupted` | terminal | — | — | — |
| `cancelled` | terminal | — | — | — |

## Transitions

### run_store_lifecycle

Runs advance through staged, running, and stopping to terminal outcomes,
with explicit resume/retry edges from interrupted and failed back to
running guarded by generation compare-and-swap.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `staged` | `start(RunID, Generation)` | — | `generation + 1` | — | `running` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `staged` | `succeed(RunID, Generation)` | — | — | — | `succeeded` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `staged` | `fail(RunID, Generation)` | — | `generation + 1` | — | `failed` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `staged` | `interrupt(RunID, Generation)` | — | `generation + 1` | — | `interrupted` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `staged` | `cancel(RunID, Generation)` | — | — | — | `cancelled` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `running` | `stop(RunID, Generation)` | — | — | — | `stopping` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `running` | `succeed(RunID, Generation)` | — | — | — | `succeeded` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `running` | `fail(RunID, Generation)` | — | `generation + 1` | — | `failed` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `running` | `interrupt(RunID, Generation)` | — | `generation + 1` | — | `interrupted` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `running` | `cancel(RunID, Generation)` | — | — | — | `cancelled` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `stopping` | `succeed(RunID, Generation)` | — | — | — | `succeeded` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `stopping` | `fail(RunID, Generation)` | — | `generation + 1` | — | `failed` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `stopping` | `interrupt(RunID, Generation)` | — | `generation + 1` | — | `interrupted` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `stopping` | `cancel(RunID, Generation)` | — | — | — | `cancelled` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `interrupted` | `resume(RunID, Generation)` | — | `generation + 1` | — | `running` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
| `failed` | `resume(RunID, Generation)` | — | `generation + 1` | — | `running` | `runner` | `Apply in tools/tillr-run/run/apply.go` |
